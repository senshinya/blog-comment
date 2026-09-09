package translation

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"strings"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
)

type SettingsView struct {
	Enabled   bool   `json:"enabled"`
	BaseURL   string `json:"base_url"`
	Model     string `json:"model"`
	HasAPIKey bool   `json:"has_api_key"`
}

type SettingsInput struct {
	Enabled bool    `json:"enabled"`
	BaseURL string  `json:"base_url"`
	Model   string  `json:"model"`
	APIKey  *string `json:"api_key,omitempty"`
}

type Service struct {
	store  *store.Store
	secret []byte
}

func NewService(st *store.Store, secret []byte) *Service {
	return &Service{store: st, secret: append([]byte(nil), secret...)}
}

func (s *Service) Settings(ctx context.Context) (SettingsView, error) {
	c, err := s.store.GetTranslationSettings(ctx)
	return SettingsView{Enabled: c.Enabled, BaseURL: c.BaseURL, Model: c.Model, HasAPIKey: len(c.EncryptedAPIKey) > 0}, err
}

func (s *Service) cipher() (cipher.AEAD, error) {
	if len(s.secret) == 0 {
		return nil, errors.New("translation encryption unavailable")
	}
	key := sha256.Sum256(append([]byte("blog-comment:translation-api-key:v1:"), s.secret...))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func (s *Service) encrypt(key string) ([]byte, error) {
	a, err := s.cipher()
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, a.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return nil, err
	}
	return a.Seal(nonce, nonce, []byte(key), []byte("translation_settings")), nil
}

func (s *Service) decrypt(data []byte) (string, error) {
	a, err := s.cipher()
	if err != nil {
		return "", err
	}
	if len(data) < a.NonceSize() {
		return "", errors.New("translation key unavailable")
	}
	plaintext, err := a.Open(nil, data[:a.NonceSize()], data[a.NonceSize():], []byte("translation_settings"))
	if err != nil {
		return "", errors.New("translation key unavailable")
	}
	return string(plaintext), nil
}

// SaveSettings is called only after the admin service has authorized the owner.
func (s *Service) SaveSettings(ctx context.Context, actorID int64, requestID string, input SettingsInput) error {
	if actorID <= 0 {
		return apperr.ErrForbidden
	}
	if len(requestID) == 0 || len(requestID) > 128 || strings.ContainsAny(requestID, "\r\n\t ") {
		return apperr.Invalid("request_id", "格式不正确")
	}
	return s.store.Tx(ctx, func(tx *store.Store) error {
		current, err := tx.LockTranslationSettings(ctx)
		if err != nil {
			return err
		}
		key := ""
		if input.APIKey != nil {
			key = *input.APIKey
		} else if len(current.EncryptedAPIKey) > 0 {
			if input.Enabled {
				key, err = s.decrypt(current.EncryptedAPIKey)
				if err != nil {
					return err
				}
			} else {
				key = "stored-key"
			}
		}
		cfg := ClientConfig{BaseURL: strings.TrimRight(strings.TrimSpace(input.BaseURL), "/"), Model: strings.TrimSpace(input.Model), APIKey: key}
		if input.Enabled || cfg.BaseURL != "" || cfg.Model != "" || key != "" {
			if err := ValidateClientConfig(cfg); err != nil {
				return apperr.Invalid("translation", "请填写有效的 API 端点、Key 和 model")
			}
		}
		encrypted := current.EncryptedAPIKey
		if input.APIKey != nil {
			encrypted = nil
			if key != "" {
				encrypted, err = s.encrypt(key)
				if err != nil {
					return err
				}
			}
		}
		if encrypted == nil {
			encrypted = []byte{}
		}
		if err := tx.SaveTranslationSettings(ctx, store.TranslationSettings{Enabled: input.Enabled, BaseURL: cfg.BaseURL, Model: cfg.Model, EncryptedAPIKey: encrypted}); err != nil {
			return err
		}
		if err := tx.RestartCommentTranslations(ctx); err != nil {
			return err
		}
		return tx.InsertAdminAudit(ctx, store.AdminAudit{ActorUserID: actorID, Action: "translation.configure", ResourceType: "system", Outcome: "succeeded", RequestID: requestID})
	})
}

func (s *Service) clientConfig(ctx context.Context) (ClientConfig, bool, error) {
	c, err := s.store.GetTranslationSettings(ctx)
	if err != nil {
		return ClientConfig{}, false, err
	}
	cfg := ClientConfig{BaseURL: c.BaseURL, Model: c.Model}
	if !c.Enabled {
		return cfg, false, nil
	}
	cfg.APIKey, err = s.decrypt(c.EncryptedAPIKey)
	return cfg, true, err
}

func (s *Service) Check(ctx context.Context) error {
	cfg, enabled, err := s.clientConfig(ctx)
	if err != nil {
		return err
	}
	if !enabled {
		return errors.New("translation not configured")
	}
	client, err := NewClient(cfg)
	if err != nil {
		return err
	}
	return client.Check(ctx)
}
