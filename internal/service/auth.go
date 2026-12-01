package service

import (
	"context"
	"crypto/subtle"
	"errors"
	"strings"
)

var ErrUnauthorized = errors.New("密钥无效或已失效")

type Identity struct {
	ID   string
	Name string
	Role string
}

type AuthService struct {
	adminKey string
}

func NewAuthService(adminKey string) *AuthService {
	return &AuthService{adminKey: adminKey}
}

func (s *AuthService) Authenticate(_ context.Context, authorization string) (Identity, error) {
	scheme, key, ok := strings.Cut(authorization, " ")
	if !ok || !strings.EqualFold(scheme, "bearer") || key == "" {
		return Identity{}, ErrUnauthorized
	}
	if subtle.ConstantTimeCompare([]byte(key), []byte(s.adminKey)) != 1 {
		return Identity{}, ErrUnauthorized
	}
	return Identity{ID: "admin", Name: "管理员", Role: "admin"}, nil
}
