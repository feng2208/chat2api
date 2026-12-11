package protocol

import (
	"html"
	"strings"
	"unicode/utf8"
)

// DefaultStripTags lists the XML-style markup tags removed from upstream AI
// replies when strip_tags is not overridden in configuration.
var DefaultStripTags = []string{"Cite"}

// ResolveStripTags normalizes configured tag names. A nil slice falls back to
// DefaultStripTags, while an explicitly empty non-nil slice disables tag stripping.
func ResolveStripTags(tags []string) []string {
	if tags == nil {
		out := make([]string, len(DefaultStripTags))
		copy(out, DefaultStripTags)
		return out
	}
	out := make([]string, 0, len(tags))
	seen := make(map[string]bool, len(tags))
	for _, raw := range tags {
		name := normalizeTagName(raw)
		if name == "" {
			continue
		}
		lower := strings.ToLower(name)
		if seen[lower] {
			continue
		}
		seen[lower] = true
		out = append(out, name)
	}
	return out
}

func normalizeTagName(raw string) string {
	name := strings.TrimSpace(raw)
	name = strings.TrimPrefix(name, "</")
	name = strings.TrimPrefix(name, "<")
	name = strings.TrimSuffix(name, "/>")
	name = strings.TrimSuffix(name, ">")
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	for i := 0; i < len(name); i++ {
		if i == 0 && !isASCIIAlpha(name[i]) {
			return ""
		}
		if !isTagNameChar(name[i]) {
			return ""
		}
	}
	return name
}

// CleanReplyText strips configured tags and converts <Link .../> tags to Markdown links.
func CleanReplyText(text string, stripTags []string) string {
	cleaner := NewReplyCleaner(stripTags)
	return cleaner.Write(text) + cleaner.Flush()
}

// ReplyCleaner incrementally strips configured tags (both self-closing and
// paired forms) and converts <Link url="..." title="..."/> tags to Markdown
// links across streaming chunks.
type ReplyCleaner struct {
	stripSet          map[string]bool
	buf               string
	pendingSpace      string
	strippedSinceEmit bool
	atStart           bool
}

// NewReplyCleaner builds a streaming cleaner for the given tag list.
func NewReplyCleaner(stripTags []string) *ReplyCleaner {
	resolved := ResolveStripTags(stripTags)
	stripSet := make(map[string]bool, len(resolved))
	for _, tag := range resolved {
		stripSet[strings.ToLower(tag)] = true
	}
	return &ReplyCleaner{
		stripSet: stripSet,
		atStart:  true,
	}
}

// Write processes the next text chunk and returns any safely finalized output.
func (c *ReplyCleaner) Write(chunk string) string {
	if chunk == "" {
		return ""
	}
	c.buf += chunk
	var out strings.Builder
	c.process(false, &out)
	return out.String()
}

// Flush finalizes any buffered text at the end of the stream.
func (c *ReplyCleaner) Flush() string {
	var out strings.Builder
	c.process(true, &out)
	if c.pendingSpace != "" {
		if !c.strippedSinceEmit {
			out.WriteString(c.pendingSpace)
		}
		c.pendingSpace = ""
	}
	c.strippedSinceEmit = false
	return out.String()
}

func (c *ReplyCleaner) process(eof bool, out *strings.Builder) {
	for len(c.buf) > 0 {
		idx := strings.IndexByte(c.buf, '<')
		if idx < 0 {
			emitLen := len(c.buf)
			if !eof {
				emitLen = completeUTF8PrefixLen(c.buf)
			}
			if emitLen == 0 {
				return
			}
			c.emitPlain(c.buf[:emitLen], out)
			c.buf = c.buf[emitLen:]
			if len(c.buf) > 0 {
				return
			}
			break
		}
		if idx > 0 {
			c.emitPlain(c.buf[:idx], out)
			c.buf = c.buf[idx:]
		}

		// Now c.buf[0] == '<'.
		if len(c.buf) == 1 {
			if !eof {
				return
			}
			c.emitPlain("<", out)
			c.buf = ""
			break
		}

		if c.buf[1] == '/' {
			nameEnd := scanTagNameEnd(c.buf, 2)
			if nameEnd == len(c.buf) {
				prefix := strings.ToLower(c.buf[2:])
				if !eof && hasPrefixInSet(c.stripSet, prefix) {
					return
				}
				c.emitPlain(c.buf, out)
				c.buf = ""
				break
			}
			if nameEnd == 2 {
				c.emitPlain(c.buf[:2], out)
				c.buf = c.buf[2:]
				continue
			}
			name := strings.ToLower(c.buf[2:nameEnd])
			if !c.stripSet[name] || !isTagCloseTerminator(c.buf[nameEnd]) {
				c.emitPlain(c.buf[:nameEnd], out)
				c.buf = c.buf[nameEnd:]
				continue
			}
			closeEnd := strings.IndexByte(c.buf[nameEnd:], '>')
			if closeEnd < 0 {
				if !eof {
					return
				}
				c.buf = ""
				c.strippedSinceEmit = true
				break
			}
			c.buf = c.buf[nameEnd+closeEnd+1:]
			c.strippedSinceEmit = true
			continue
		}

		if !isASCIIAlpha(c.buf[1]) {
			c.emitPlain("<", out)
			c.buf = c.buf[1:]
			continue
		}

		nameEnd := scanTagNameEnd(c.buf, 1)
		if nameEnd == len(c.buf) {
			prefix := strings.ToLower(c.buf[1:])
			if !eof && (strings.HasPrefix("link", prefix) || hasPrefixInSet(c.stripSet, prefix)) {
				return
			}
			c.emitPlain(c.buf, out)
			c.buf = ""
			break
		}

		name := strings.ToLower(c.buf[1:nameEnd])
		if (!c.stripSet[name] && name != "link") || !isTagDelimiter(c.buf[nameEnd]) {
			c.emitPlain(c.buf[:nameEnd], out)
			c.buf = c.buf[nameEnd:]
			continue
		}

		tagEnd, selfClosing, attrEnd, ok := scanTagHeaderEnd(c.buf, nameEnd)
		if !ok {
			if !eof {
				return
			}
			if name == "link" && !c.stripSet[name] {
				c.emitPlain(c.buf, out)
			} else {
				c.strippedSinceEmit = true
			}
			c.buf = ""
			break
		}

		attrRaw := c.buf[nameEnd:attrEnd]
		if selfClosing {
			if name == "link" {
				if md, converted := renderMarkdownLink(attrRaw, ""); converted {
					c.emitPlain(md, out)
					c.buf = c.buf[tagEnd+1:]
					continue
				}
				if c.stripSet[name] {
					c.buf = c.buf[tagEnd+1:]
					c.strippedSinceEmit = true
					continue
				}
				c.emitPlain(c.buf[:tagEnd+1], out)
				c.buf = c.buf[tagEnd+1:]
				continue
			}
			c.buf = c.buf[tagEnd+1:]
			c.strippedSinceEmit = true
			continue
		}

		if name == "link" && !hasLinkTarget(attrRaw) && !c.stripSet[name] {
			c.emitPlain(c.buf[:tagEnd+1], out)
			c.buf = c.buf[tagEnd+1:]
			continue
		}

		closeStart, closeEnd, found := findMatchingCloseTag(c.buf, tagEnd+1, name)
		if !found {
			if !eof {
				return
			}
			if name == "link" {
				if md, converted := renderMarkdownLink(attrRaw, ""); converted {
					c.emitPlain(md, out)
					c.buf = c.buf[tagEnd+1:]
					continue
				}
				if c.stripSet[name] {
					c.buf = ""
					c.strippedSinceEmit = true
					break
				}
				c.emitPlain(c.buf[:tagEnd+1], out)
				c.buf = c.buf[tagEnd+1:]
				continue
			}
			c.buf = ""
			c.strippedSinceEmit = true
			break
		}

		if name == "link" {
			inner := c.buf[tagEnd+1 : closeStart]
			if md, converted := renderMarkdownLink(attrRaw, inner); converted {
				c.emitPlain(md, out)
				c.buf = c.buf[closeEnd+1:]
				continue
			}
			if c.stripSet[name] {
				c.buf = c.buf[closeEnd+1:]
				c.strippedSinceEmit = true
				continue
			}
			c.emitPlain(c.buf[:closeEnd+1], out)
			c.buf = c.buf[closeEnd+1:]
			continue
		}

		c.buf = c.buf[closeEnd+1:]
		c.strippedSinceEmit = true
	}
}

func (c *ReplyCleaner) emitPlain(chunk string, out *strings.Builder) {
	if chunk == "" {
		return
	}
	trimmed := strings.TrimRight(chunk, " \t")
	if trimmed == "" {
		if c.strippedSinceEmit {
			if c.atStart {
				c.pendingSpace = ""
				return
			}
			c.pendingSpace = chunk
			return
		}
		c.pendingSpace += chunk
		return
	}

	if c.strippedSinceEmit {
		if c.atStart {
			c.pendingSpace = ""
			chunk = strings.TrimLeft(chunk, " \t")
		} else if c.pendingSpace != "" {
			first, _ := utf8.DecodeRuneInString(chunk)
			if first == ' ' || first == '\t' || first == '\n' || first == '\r' || isPunctuationAfterRemovedTag(first) {
				c.pendingSpace = ""
			}
		}
		c.strippedSinceEmit = false
	}

	trimmed = strings.TrimRight(chunk, " \t")
	if trimmed == "" {
		c.pendingSpace += chunk
		return
	}
	if c.pendingSpace != "" {
		out.WriteString(c.pendingSpace)
		c.pendingSpace = ""
		c.atStart = false
	}
	out.WriteString(trimmed)
	c.atStart = false
	if len(trimmed) < len(chunk) {
		c.pendingSpace = chunk[len(trimmed):]
	}
}

func completeUTF8PrefixLen(s string) int {
	n := len(s)
	if n == 0 || s[n-1] < utf8.RuneSelf {
		return n
	}
	start := n - 1
	for start > 0 && n-start < 4 && (s[start]&0xC0) == 0x80 {
		start--
	}
	r, size := utf8.DecodeRuneInString(s[start:])
	if r == utf8.RuneError && size == 1 && !utf8.FullRuneInString(s[start:]) {
		return start
	}
	return n
}

func scanTagNameEnd(s string, start int) int {
	i := start
	for i < len(s) && isTagNameChar(s[i]) {
		i++
	}
	return i
}

func scanTagHeaderEnd(s string, start int) (tagEnd int, selfClosing bool, attrEnd int, ok bool) {
	var quote byte
	for i := start; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			continue
		}
		if ch == '>' {
			j := i - 1
			for j >= start && (s[j] == ' ' || s[j] == '\t') {
				j--
			}
			if j >= start && s[j] == '/' {
				return i, true, j, true
			}
			return i, false, i, true
		}
	}
	return 0, false, 0, false
}

func findMatchingCloseTag(s string, start int, targetName string) (closeStart int, closeEnd int, found bool) {
	depth := 1
	i := start
	for i < len(s) {
		rel := strings.IndexByte(s[i:], '<')
		if rel < 0 {
			return 0, 0, false
		}
		pos := i + rel
		if pos+1 >= len(s) {
			return 0, 0, false
		}
		if s[pos+1] == '/' {
			nameEnd := scanTagNameEnd(s, pos+2)
			if nameEnd == len(s) {
				return 0, 0, false
			}
			if nameEnd > pos+2 && strings.EqualFold(s[pos+2:nameEnd], targetName) && isTagCloseTerminator(s[nameEnd]) {
				gt := strings.IndexByte(s[nameEnd:], '>')
				if gt < 0 {
					return 0, 0, false
				}
				endIdx := nameEnd + gt
				depth--
				if depth == 0 {
					return pos, endIdx, true
				}
				i = endIdx + 1
				continue
			}
			i = pos + 2
			continue
		}
		if isASCIIAlpha(s[pos+1]) {
			nameEnd := scanTagNameEnd(s, pos+1)
			if nameEnd == len(s) {
				return 0, 0, false
			}
			if strings.EqualFold(s[pos+1:nameEnd], targetName) && isTagDelimiter(s[nameEnd]) {
				tagEnd, selfClosing, _, ok := scanTagHeaderEnd(s, nameEnd)
				if !ok {
					return 0, 0, false
				}
				if !selfClosing {
					depth++
				}
				i = tagEnd + 1
				continue
			}
			i = pos + 1
			continue
		}
		i = pos + 1
	}
	return 0, 0, false
}

func hasPrefixInSet(set map[string]bool, prefix string) bool {
	for name := range set {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func hasLinkTarget(attrRaw string) bool {
	attrs := parseTagAttributes(attrRaw)
	return strings.TrimSpace(attrs["url"]) != "" || strings.TrimSpace(attrs["href"]) != ""
}

func renderMarkdownLink(attrRaw string, inner string) (string, bool) {
	attrs := parseTagAttributes(attrRaw)
	link := strings.TrimSpace(attrs["url"])
	if link == "" {
		link = strings.TrimSpace(attrs["href"])
	}
	if link == "" {
		return "", false
	}
	label := cleanLinkLabel(attrs["title"])
	if label == "" {
		label = cleanLinkLabel(inner)
	}
	if label == "" {
		label = link
	}
	return "[" + label + "](" + link + ")", true
}

func cleanLinkLabel(value string) string {
	value = strings.ReplaceAll(value, "\r\n", " ")
	value = strings.ReplaceAll(value, "\n", " ")
	value = strings.ReplaceAll(value, "\r", " ")
	return strings.TrimSpace(value)
}

func parseTagAttributes(raw string) map[string]string {
	attrs := map[string]string{}
	i := 0
	for i < len(raw) {
		for i < len(raw) && isTagSpace(raw[i]) {
			i++
		}
		if i >= len(raw) {
			break
		}
		keyStart := i
		for i < len(raw) && !isTagSpace(raw[i]) && raw[i] != '=' {
			i++
		}
		key := strings.ToLower(raw[keyStart:i])
		for i < len(raw) && isTagSpace(raw[i]) {
			i++
		}
		if i >= len(raw) || raw[i] != '=' {
			if key != "" {
				attrs[key] = ""
			}
			continue
		}
		i++
		for i < len(raw) && isTagSpace(raw[i]) {
			i++
		}
		if i >= len(raw) {
			if key != "" {
				attrs[key] = ""
			}
			break
		}
		var val string
		if raw[i] == '"' || raw[i] == '\'' {
			q := raw[i]
			i++
			valStart := i
			for i < len(raw) && raw[i] != q {
				i++
			}
			val = raw[valStart:i]
			if i < len(raw) && raw[i] == q {
				i++
			}
		} else {
			valStart := i
			for i < len(raw) && !isTagSpace(raw[i]) {
				i++
			}
			val = raw[valStart:i]
		}
		if key != "" {
			attrs[key] = html.UnescapeString(val)
		}
	}
	return attrs
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isTagNameChar(b byte) bool {
	return isASCIIAlpha(b) || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func isTagSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func isTagDelimiter(b byte) bool {
	return isTagSpace(b) || b == '/' || b == '>'
}

func isTagCloseTerminator(b byte) bool {
	return isTagSpace(b) || b == '>'
}

func isPunctuationAfterRemovedTag(r rune) bool {
	switch r {
	case '.', ',', ';', ':', '!', '?', ')', ']', '}',
		'。', '，', '；', '：', '！', '？', '、', '）', '》', '」', '』', '】':
		return true
	default:
		return false
	}
}
