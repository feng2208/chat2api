package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/basketikun/chatgpt2api/internal/config"
	"github.com/basketikun/chatgpt2api/internal/protocol"
	"github.com/basketikun/chatgpt2api/internal/repository"
	chatgpt "github.com/basketikun/chatgpt2api/internal/upstream"
	"github.com/disintegration/imaging"
)

type ConversationRunner func(ctx context.Context, token string, accountID string, cfg *config.Config, req chatgpt.ConversationRequest) (chatgpt.ConversationResult, error)

type conversationMutex struct {
	mu   sync.Mutex
	refs int
}

type AIService struct {
	accounts    *AccountService
	catalog     *CatalogService
	images      *ImageService
	config      *config.Config
	repo        *repository.Repository
	cacheMu     sync.Mutex
	cache       map[string]cachedProtocol
	convLocksMu sync.Mutex
	convLocks   map[string]*conversationMutex
	runConv     ConversationRunner
}

type cachedProtocol struct {
	Value     json.RawMessage
	ExpiresAt time.Time
}

type ImageRequest struct {
	Prompt         string
	Model          string
	Count          int
	Size           string
	Quality        string
	ResponseFormat string
	BaseURL        string
	Stream         bool
	Images         [][]byte
	ImageNames     []string
	ImageMIMEs     []string
	Masks          [][]byte
	MaskNames      []string
	MaskMIMEs      []string
}

type ImageResult struct {
	B64           string
	URL           string
	RevisedPrompt string
}

type ImageError struct {
	Err            error
	Status         int
	Type           string
	Code           string
	Param          any
	ConversationID string
	AccountEmail   string
}

func (e *ImageError) Error() string { return e.Err.Error() }

func NewAIService(accounts *AccountService, catalog *CatalogService, images *ImageService, config *config.Config) *AIService {
	var repo *repository.Repository
	if accounts != nil {
		repo = accounts.repo
	}
	return &AIService{
		accounts:  accounts,
		catalog:   catalog,
		images:    images,
		config:    config,
		repo:      repo,
		cache:     map[string]cachedProtocol{},
		convLocks: map[string]*conversationMutex{},
		runConv:   defaultConversationRunner,
	}
}

func defaultConversationRunner(ctx context.Context, token string, accountID string, cfg *config.Config, req chatgpt.ConversationRequest) (chatgpt.ConversationResult, error) {
	return chatgpt.NewOpenAIBackendAPI(token, cfg).WithAccountID(accountID).RunConversation(ctx, req)
}

func (s *AIService) WithConversationRunner(runner ConversationRunner) *AIService {
	if runner != nil {
		s.runConv = runner
	}
	return s
}

func (s *AIService) conversationRunner() ConversationRunner {
	if s.runConv != nil {
		return s.runConv
	}
	return defaultConversationRunner
}

func (s *AIService) lockConversation(externalID string) func() {
	s.convLocksMu.Lock()
	if s.convLocks == nil {
		s.convLocks = map[string]*conversationMutex{}
	}
	entry, ok := s.convLocks[externalID]
	if !ok {
		entry = &conversationMutex{}
		s.convLocks[externalID] = entry
	}
	entry.refs++
	s.convLocksMu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		s.convLocksMu.Lock()
		entry.refs--
		if entry.refs == 0 && s.convLocks[externalID] == entry {
			delete(s.convLocks, externalID)
		}
		s.convLocksMu.Unlock()
	}
}

var ErrConversationMismatch = errors.New("不能在对话中途切换到该模型，请选择其他模型")

type ConversationTurn struct {
	ExternalID                 string
	AssistantMessageID         string
	PreviousAssistantMessageID string
	Model                      string
	Messages                   []map[string]any
	Effort                     string
	Search                     bool
}

type ConversationOutput struct {
	Text      string
	Citations []protocol.SearchCitation
}

func (s *AIService) TextWithConversation(ctx context.Context, turn ConversationTurn, delta func(string) error) (string, error) {
	out, err := s.TextWithConversationResult(ctx, turn, delta)
	return out.Text, err
}

func (s *AIService) TextWithConversationResult(ctx context.Context, turn ConversationTurn, delta func(string) error) (ConversationOutput, error) {
	turn.ExternalID = strings.TrimSpace(turn.ExternalID)
	if turn.ExternalID == "" {
		return ConversationOutput{}, errors.New("X-Conversation-Id header is required")
	}
	turn.AssistantMessageID = strings.TrimSpace(turn.AssistantMessageID)
	if turn.AssistantMessageID == "" {
		return ConversationOutput{}, errors.New("X-Assistant-Message-Id header is required")
	}
	turn.PreviousAssistantMessageID = strings.TrimSpace(turn.PreviousAssistantMessageID)
	if s.repo == nil {
		return ConversationOutput{}, errors.New("conversation repository is not configured")
	}
	modelName := turn.Model
	if modelName == "" {
		modelName = s.config.DefaultModel
	}
	backendModel := modelName
	if turn.Search {
		backendModel = s.config.DefaultModel
	}
	var accountTypes map[string]bool
	if backendModel != "auto" {
		var err error
		accountTypes, err = s.catalog.AccountTypesForModel(ctx, backendModel)
		if err != nil {
			return ConversationOutput{}, err
		}
	}
	unlock := s.lockConversation(turn.ExternalID)
	defer unlock()

	binding, bindErr := s.repo.ConversationByExternalID(ctx, turn.ExternalID)
	if bindErr != nil && !errors.Is(bindErr, repository.ErrNotFound) {
		return ConversationOutput{}, bindErr
	}
	if errors.Is(bindErr, repository.ErrNotFound) {
		if turn.PreviousAssistantMessageID != "" {
			return ConversationOutput{}, fmt.Errorf("%w: conversation %q has no prior record for X-Previous-Assistant-Message-Id %q", ErrConversationMismatch, turn.ExternalID, turn.PreviousAssistantMessageID)
		}
		return s.startBoundConversation(ctx, turn.ExternalID, turn.AssistantMessageID, backendModel, accountTypes, turn.Messages, turn.Effort, turn.Search, delta)
	}
	if turn.PreviousAssistantMessageID == "" || turn.PreviousAssistantMessageID != binding.LastAssistantMessageID {
		return ConversationOutput{}, fmt.Errorf("%w: expected X-Previous-Assistant-Message-Id %q, got %q", ErrConversationMismatch, binding.LastAssistantMessageID, turn.PreviousAssistantMessageID)
	}
	return s.continueBoundConversation(ctx, binding, turn.AssistantMessageID, backendModel, accountTypes, turn.Messages, turn.Effort, turn.Search, delta)
}

func (s *AIService) startBoundConversation(ctx context.Context, externalID string, assistantMessageID string, backendModel string, accountTypes map[string]bool, messages []map[string]any, effort string, search bool, delta func(string) error) (ConversationOutput, error) {
	output := strings.Builder{}
	var citations []protocol.SearchCitation
	var err error
	attempted := map[string]bool{}
	runner := s.conversationRunner()
	for {
		token, tokenErr := s.accounts.TextTokenForModel(ctx, attempted, accountTypes, backendModel)
		if tokenErr != nil {
			err = tokenErr
			break
		}
		attempted[token] = true
		account, accountErr := s.accounts.Account(ctx, token)
		if accountErr != nil {
			err = accountErr
			break
		}
		email := ""
		if account.Email != nil {
			email = *account.Email
		}
		if email == "" {
			email = tokenEmail(token)
		}
		emitted := false
		filter := newUpstreamTextFilter(s.stripTags(), search, &output, delta)
		result, runErr := runner(ctx, token, account.AccountID, s.config, chatgpt.ConversationRequest{
			Messages:    messages,
			Model:       backendModel,
			Effort:      effort,
			Search:      search,
			RequireText: true,
			Delta: func(value string) error {
				emitted = true
				return filter.Write(value)
			},
		})
		err = runErr
		if err == nil {
			s.accounts.MarkTextUsed(ctx, token)
			citations = result.Citations
			if flushErr := filter.Flush(); flushErr != nil {
				return ConversationOutput{Text: output.String(), Citations: citations}, flushErr
			}
			if result.ConversationID == "" {
				return ConversationOutput{Text: output.String(), Citations: citations}, errors.New("upstream did not return conversation_id")
			}
			if _, saveErr := s.repo.SaveConversation(ctx, repository.Conversation{
				ExternalID:             externalID,
				ConversationID:         result.ConversationID,
				ParentMessageID:        result.MessageID,
				LastAssistantMessageID: assistantMessageID,
				AccountEmail:           email,
			}); saveErr != nil {
				return ConversationOutput{Text: output.String(), Citations: citations}, saveErr
			}
			break
		}
		s.accounts.RecordTextError(ctx, token, err)
		slog.Warn("upstream bound conversation start failed", "account", email, "model", backendModel, "external_id", externalID, "response_started", emitted, "error", err)
		if emitted || !invalidTokenError(err) {
			break
		}
		refreshed, refreshErr := s.accounts.RefreshToken(ctx, token, true)
		if refreshErr == nil && refreshed != "" && refreshed != token && !attempted[refreshed] {
			continue
		}
		s.accounts.RemoveInvalid(ctx, token)
	}
	return ConversationOutput{Text: output.String(), Citations: citations}, err
}

func (s *AIService) continueBoundConversation(ctx context.Context, binding repository.Conversation, assistantMessageID string, backendModel string, accountTypes map[string]bool, messages []map[string]any, effort string, search bool, delta func(string) error) (ConversationOutput, error) {
	token, err := s.accounts.PinnedTextToken(ctx, binding.AccountEmail, accountTypes, backendModel)
	if err != nil {
		return ConversationOutput{}, err
	}
	runner := s.conversationRunner()
	refreshedTried := false
	for {
		account, accountErr := s.accounts.Account(ctx, token)
		if accountErr != nil {
			return ConversationOutput{}, fmt.Errorf("%w: %v", ErrPinnedAccountUnavailable, accountErr)
		}
		output := strings.Builder{}
		emitted := false
		filter := newUpstreamTextFilter(s.stripTags(), search, &output, delta)
		result, runErr := runner(ctx, token, account.AccountID, s.config, chatgpt.ConversationRequest{
			Messages:        messages,
			Model:           backendModel,
			Effort:          effort,
			Search:          search,
			RequireText:     true,
			ConversationID:  binding.ConversationID,
			ParentMessageID: binding.ParentMessageID,
			Delta: func(value string) error {
				emitted = true
				return filter.Write(value)
			},
		})
		if runErr == nil {
			s.accounts.MarkTextUsed(ctx, token)
			if flushErr := filter.Flush(); flushErr != nil {
				return ConversationOutput{Text: output.String(), Citations: result.Citations}, flushErr
			}
			if result.ConversationID != "" {
				binding.ConversationID = result.ConversationID
			}
			if result.MessageID != "" {
				binding.ParentMessageID = result.MessageID
			}
			binding.LastAssistantMessageID = assistantMessageID
			if _, saveErr := s.repo.SaveConversation(ctx, binding); saveErr != nil {
				return ConversationOutput{Text: output.String(), Citations: result.Citations}, saveErr
			}
			return ConversationOutput{Text: output.String(), Citations: result.Citations}, nil
		}
		s.accounts.RecordTextError(ctx, token, runErr)
		slog.Warn("upstream bound conversation failed", "account", binding.AccountEmail, "model", backendModel, "external_id", binding.ExternalID, "response_started", emitted, "error", runErr)
		if emitted || !invalidTokenError(runErr) {
			return ConversationOutput{Text: output.String(), Citations: result.Citations}, runErr
		}
		if !refreshedTried {
			refreshedTried = true
			refreshed, refreshErr := s.accounts.RefreshToken(ctx, token, true)
			if refreshErr == nil && refreshed != "" && refreshed != token {
				token = refreshed
				continue
			}
		}
		s.accounts.RemoveInvalid(ctx, token)
		return ConversationOutput{Text: output.String(), Citations: result.Citations}, fmt.Errorf("%w: %v", ErrPinnedAccountUnavailable, runErr)
	}
}

func (s *AIService) Text(ctx context.Context, modelName string, messages []map[string]any, effort string, search bool, delta func(string) error) (string, error) {
	if modelName == "" {
		modelName = s.config.DefaultModel
	}
	backendModel := modelName
	if search {
		backendModel = s.config.DefaultModel
	}
	output := strings.Builder{}
	var err error
	accountTypes := map[string]bool(nil)
	if backendModel != "auto" {
		accountTypes, err = s.catalog.AccountTypesForModel(ctx, backendModel)
		if err != nil {
			return "", err
		}
	}
	attempted, conversationID, email := map[string]bool{}, "", ""
	for {
		token, tokenErr := s.accounts.TextTokenForModel(ctx, attempted, accountTypes, backendModel)
		if tokenErr != nil {
			err = tokenErr
			break
		}
		attempted[token] = true
		account, accountErr := s.accounts.Account(ctx, token)
		if accountErr != nil {
			err = accountErr
			break
		}
		email = ""
		if account.Email != nil {
			email = *account.Email
		}
		client := chatgpt.NewOpenAIBackendAPI(token, s.config).WithAccountID(account.AccountID)
		emitted := false
		filter := newUpstreamTextFilter(s.stripTags(), search, &output, delta)
		conversationID, err = client.StartConversation(ctx, messages, backendModel, effort, nil, search, func(value string) error {
			emitted = true
			return filter.Write(value)
		})
		if err == nil {
			s.accounts.MarkTextUsed(ctx, token)
			if flushErr := filter.Flush(); flushErr != nil {
				return output.String(), flushErr
			}
			if s.config.Account.RemoveConversation && conversationID != "" {
				client.DeleteConversation(context.Background(), conversationID)
			}
			break
		}
		s.accounts.RecordTextError(ctx, token, err)
		slog.Warn("upstream text failed", "account", email, "model", backendModel, "response_started", emitted, "error", err)
		if emitted || !invalidTokenError(err) {
			break
		}
		refreshed, refreshErr := s.accounts.RefreshToken(ctx, token, true)
		if refreshErr == nil && refreshed != "" && refreshed != token && !attempted[refreshed] {
			continue
		}
		s.accounts.RemoveInvalid(ctx, token)
	}
	return output.String(), err
}

func (s *AIService) stripTags() []string {
	if s == nil || s.config == nil {
		return nil
	}
	return s.config.StripTags
}

type upstreamTextFilter struct {
	search       bool
	rawSearch    string
	cleanSearch  string
	replyCleaner *protocol.ReplyCleaner
	output       *strings.Builder
	delta        func(string) error
}

func newUpstreamTextFilter(stripTags []string, search bool, output *strings.Builder, delta func(string) error) *upstreamTextFilter {
	return &upstreamTextFilter{
		search:       search,
		replyCleaner: protocol.NewReplyCleaner(stripTags),
		output:       output,
		delta:        delta,
	}
}

func (f *upstreamTextFilter) Write(value string) error {
	if f.search {
		f.rawSearch += value
		next := protocol.CleanSearchText(f.rawSearch)
		if !strings.HasPrefix(next, f.cleanSearch) {
			return nil
		}
		value = strings.TrimPrefix(next, f.cleanSearch)
		f.cleanSearch = next
		if value == "" {
			return nil
		}
	}
	cleaned := f.replyCleaner.Write(value)
	if cleaned == "" {
		return nil
	}
	f.output.WriteString(cleaned)
	if f.delta != nil {
		return f.delta(cleaned)
	}
	return nil
}

func (f *upstreamTextFilter) Flush() error {
	tail := f.replyCleaner.Flush()
	if tail == "" {
		return nil
	}
	f.output.WriteString(tail)
	if f.delta != nil {
		return f.delta(tail)
	}
	return nil
}

func (s *AIService) PrepareMessages(messages []map[string]any) []map[string]any {
	if s.config.SystemPrompt != "" {
		messages = append([]map[string]any{{"role": "system", "content": s.config.SystemPrompt}}, messages...)
	}
	if !s.config.Cache.NormalizeMessages {
		return messages
	}
	result := make([]map[string]any, 0, len(messages))
	previous := ""
	for _, message := range messages {
		if s.config.Cache.DropAssistantHistory && message["role"] == "assistant" {
			continue
		}
		data, _ := json.Marshal(message)
		signature := string(data)
		if s.config.Cache.DropAdjacentDuplicates && signature == previous {
			continue
		}
		result = append(result, message)
		previous = signature
	}
	return result
}

// ProtocolCacheKey 按接口协议分区缓存：/v1/chat/completions 与 /v1/responses
// 归一化后的 messages 可能完全相同，key 里必须带协议，否则会互相命中对方的响应格式。
func (s *AIService) ProtocolCacheKey(protocol string, body map[string]any, messages []map[string]any, stream bool) string {
	keys := []string{"frequency_penalty", "max_completion_tokens", "max_tokens", "metadata", "model", "presence_penalty", "reasoning_effort", "response_format", "seed", "stop", "stream_options", "temperature", "thinking_effort", "tool_choice", "tools", "top_p", "user", "reasoning"}
	payload := map[string]any{"protocol": protocol, "messages": messages, "stream": stream}
	for _, key := range keys {
		if value, ok := body[key]; ok {
			payload[key] = value
		}
	}
	data, _ := json.Marshal(payload)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (s *AIService) CachedProtocol(key string, stream bool, target any) bool {
	if !s.config.Cache.Enabled || s.config.Cache.TTLSeconds <= 0 || stream && !s.config.Cache.StreamCache {
		return false
	}
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	item, ok := s.cache[key]
	if !ok || time.Now().After(item.ExpiresAt) {
		delete(s.cache, key)
		return false
	}
	return json.Unmarshal(item.Value, target) == nil
}

func (s *AIService) StoreProtocol(key string, stream bool, value any) {
	if !s.config.Cache.Enabled || s.config.Cache.TTLSeconds <= 0 || stream && !s.config.Cache.StreamCache {
		return
	}
	data, err := json.Marshal(value)
	if err != nil {
		return
	}
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	now := time.Now()
	for current, item := range s.cache {
		if now.After(item.ExpiresAt) {
			delete(s.cache, current)
		}
	}
	for len(s.cache) >= max(1, s.config.Cache.MaxEntries) {
		oldest := ""
		for current, item := range s.cache {
			if oldest == "" || item.ExpiresAt.Before(s.cache[oldest].ExpiresAt) {
				oldest = current
			}
		}
		delete(s.cache, oldest)
	}
	s.cache[key] = cachedProtocol{Value: data, ExpiresAt: now.Add(time.Duration(s.config.Cache.TTLSeconds) * time.Second)}
}

// generateImage 选一个账号生成一张图；retryable 表示换号重试可能成功（内容违规和没有可用额度不会重试）。
func (s *AIService) generateImage(ctx context.Context, request ImageRequest, index int) (ImageResult, bool, error) {
	token, err := s.accounts.ImageToken(ctx)
	if err != nil {
		return ImageResult{}, false, newImageError(err)
	}
	success := false
	defer func() { s.accounts.ReleaseImageToken(context.Background(), token, success) }()
	account, _ := s.accounts.Account(ctx, token)
	email := ""
	if account.Email != nil {
		email = *account.Email
	}
	var data []byte
	conversationID := ""
	client := chatgpt.NewOpenAIBackendAPI(token, s.config).WithAccountID(account.AccountID)
	content := []any{map[string]any{"type": "text", "text": imagePrompt(request.Prompt, request.Size, request.Quality)}}
	for imageIndex, image := range request.Images {
		content = append(content, map[string]any{"type": "image", "data": image, "name": imageValue(request.ImageNames, imageIndex, "image.png"), "mime": imageValue(request.ImageMIMEs, imageIndex, "image/png")})
	}
	message := map[string]any{"role": "user", "content": content}
	if settings := imageGenerationSettings(request.Size); settings != nil {
		message["image_generation_settings"] = settings
	}
	policyText := strings.Builder{}
	conversationID, err = client.StartConversation(ctx, []map[string]any{message}, s.config.DefaultModel, "", []string{"picture_v2"}, false, func(value string) error {
		policyText.WriteString(value)
		return nil
	})
	if err == nil && policyText.Len() > 0 {
		// 生成图片后助手也会附带说明文字，只有会话里没有图片时才视为拒绝
		var ids []string
		if ids, err = client.ImageIDs(ctx, conversationID); err == nil && len(ids) == 0 {
			err = &ImageError{Err: errors.New(policyText.String()), Status: 400, Type: "invalid_request_error", Code: "content_policy_violation"}
		}
	}
	if err == nil {
		var ids []string
		ids, err = client.PollImages(ctx, conversationID)
		if err == nil {
			data, err = client.Download(ctx, conversationID, ids[0])
		}
	}
	if err != nil {
		imageErr := newImageError(err)
		imageErr.ConversationID, imageErr.AccountEmail = conversationID, email
		return ImageResult{}, imageRetryable(imageErr), imageErr
	}
	stored, err := s.images.Save(ctx, data, request.BaseURL)
	if err != nil {
		imageErr := newImageError(err)
		imageErr.ConversationID, imageErr.AccountEmail = conversationID, email
		return ImageResult{}, true, imageErr
	}
	result := ImageResult{B64: base64.StdEncoding.EncodeToString(data), URL: stored.URL, RevisedPrompt: request.Prompt}
	success = true
	slog.Debug("image generated", "position", index, "account", email, "url", stored.URL)
	return result, false, nil
}

func (s *AIService) Images(ctx context.Context, request ImageRequest) ([]ImageResult, error) {
	if request.Model == "" || request.Model == "auto" {
		request.Model = s.config.ImageModelName
	}
	if !s.IsImageModel(request.Model) {
		return nil, newImageError(fmt.Errorf("unsupported image model, supported models: %s", s.config.ImageModelName))
	}
	if request.Count < 1 || request.Count > 4 {
		return nil, errors.New("n must be between 1 and 4")
	}
	if s.config.BaseURL != "" {
		request.BaseURL = s.config.BaseURL
	}
	request.Images = applyMasks(request.Images, request.Masks)
	results := make([]ImageResult, request.Count)
	errs := make(chan error, request.Count)
	var wait sync.WaitGroup
	for index := range request.Count {
		wait.Add(1)
		go func(index int) {
			defer wait.Done()
			for attempt := 0; ; attempt++ {
				result, retryable, err := s.generateImage(ctx, request, index)
				if err == nil {
					results[index] = result
					return
				}
				if !retryable || attempt >= s.config.Image.AccountRetries || ctx.Err() != nil {
					errs <- err
					return
				}
				slog.Warn("retrying image generation with next account", "position", index, "attempt", attempt+1, "error", err)
			}
		}(index)
	}
	wait.Wait()
	close(errs)
	if err := <-errs; err != nil {
		return nil, err
	}
	return results, nil
}

func (s *AIService) IsImageModel(model string) bool { return model == s.config.ImageModelName }

func newImageError(err error) *ImageError {
	var imageErr *ImageError
	if errors.As(err, &imageErr) {
		return imageErr
	}
	// 上游 prepare 接口对会话准备参数返回 400/422 时与账号无关，换号重试没有意义。
	var upstreamErr *chatgpt.UpstreamHTTPError
	if errors.As(err, &upstreamErr) && upstreamErr.Context == "/backend-api/f/conversation/prepare" && (upstreamErr.StatusCode == http.StatusBadRequest || upstreamErr.StatusCode == http.StatusUnprocessableEntity) {
		return &ImageError{Err: err, Status: http.StatusUnprocessableEntity, Type: "invalid_request_error", Code: "upstream_prepare_rejected"}
	}
	message := strings.ToLower(err.Error())
	if strings.Contains(message, "图片额度") || strings.Contains(message, "no available") && strings.Contains(message, "image quota") {
		return &ImageError{Err: errors.New("no available image quota"), Status: 429, Type: "insufficient_quota", Code: "insufficient_quota"}
	}
	if strings.Contains(message, "content policy") || strings.Contains(message, "content_policy") || strings.Contains(message, "safety policy") {
		return &ImageError{Err: err, Status: 400, Type: "invalid_request_error", Code: "content_policy_violation"}
	}
	return &ImageError{Err: err, Status: 502, Type: "server_error", Code: "upstream_error"}
}

// imageRetryable 判断换账号重试是否有意义：内容违规和上游准备参数被拒绝都与账号无关。
func imageRetryable(err *ImageError) bool {
	return err.Code != "content_policy_violation" && err.Code != "upstream_prepare_rejected"
}

func imageValue(values []string, index int, fallback string) string {
	if index < len(values) && values[index] != "" {
		return values[index]
	}
	return fallback
}

func applyMasks(images [][]byte, masks [][]byte) [][]byte {
	if len(masks) == 0 {
		return images
	}
	result := make([][]byte, 0, len(images))
	for index, data := range images {
		source, err := imaging.Decode(bytes.NewReader(data))
		if err != nil {
			result = append(result, data)
			continue
		}
		maskData := masks[min(index, len(masks)-1)]
		mask, err := imaging.Decode(bytes.NewReader(maskData))
		if err != nil {
			result = append(result, data)
			continue
		}
		bounds := source.Bounds()
		resized := imaging.Resize(mask, bounds.Dx(), bounds.Dy(), imaging.Lanczos)
		alpha := image.NewAlpha(bounds)
		for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
			for x := bounds.Min.X; x < bounds.Max.X; x++ {
				alpha.SetAlpha(x, y, color.Alpha{A: color.GrayModel.Convert(resized.At(x, y)).(color.Gray).Y})
			}
		}
		output := image.NewNRGBA(bounds)
		draw.DrawMask(output, bounds, source, bounds.Min, alpha, bounds.Min, draw.Src)
		buffer := bytes.NewBuffer(nil)
		if png.Encode(buffer, output) == nil {
			result = append(result, buffer.Bytes())
		} else {
			result = append(result, data)
		}
	}
	return result
}

// imagePrompt 现在只把质量提示写进正文；尺寸改由 message.metadata.image_generation_settings
// 的 aspect_ratio 表达，避免把 "2048x2048" 这类客户端参数直接塞给模型。
func imagePrompt(prompt string, size string, quality string) string {
	hints := []string{}
	if quality != "" && quality != "auto" {
		hints = append(hints, "输出图片质量为 "+quality+"。")
	}
	if len(hints) == 0 {
		return prompt
	}
	return prompt + "\n\n" + strings.Join(hints, "")
}

// imageGenerationSettings 把尺寸换算成网页端支持的宽高比枚举。
func imageGenerationSettings(size string) map[string]any {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(size)), "x")
	if len(parts) != 2 {
		return nil
	}
	width, widthErr := strconv.Atoi(strings.TrimSpace(parts[0]))
	height, heightErr := strconv.Atoi(strings.TrimSpace(parts[1]))
	if widthErr != nil || heightErr != nil || width <= 0 || height <= 0 {
		return nil
	}
	ratio := float64(width) / float64(height)
	options := []struct {
		label string
		value float64
	}{{"1:1", 1}, {"4:3", 4.0 / 3}, {"3:4", 3.0 / 4}, {"16:9", 16.0 / 9}, {"9:16", 9.0 / 16}}
	best, bestDiff := "", math.MaxFloat64
	for _, option := range options {
		diff := math.Abs(math.Log(ratio / option.value))
		if diff < bestDiff {
			best, bestDiff = option.label, diff
		}
	}
	return map[string]any{"aspect_ratio": best, "image_count": 1}
}

func NewID(prefix string) string {
	return prefix + strings.ReplaceAll(fmt.Sprint(time.Now().UnixNano()), "-", "")
}
