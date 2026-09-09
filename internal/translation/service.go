package translation

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"strings"
	"time"

	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/markdown"
	"github.com/senshinya/blog-comment/internal/store"
)

type Metadata struct {
	RequestedLanguage   string `json:"requested_language"`
	Language            string `json:"language"`
	SourceLanguage      string `json:"source_language"`
	IsMachineTranslated bool   `json:"is_machine_translated"`
	TranslationStatus   string `json:"translation_status"`
}

type Input struct {
	ID       int64
	BodyHTML string
}
type Localized struct {
	Metadata
	BodyHTML string
}

func ParseLanguage(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "zh":
		return "zh", nil
	case "en":
		return "en", nil
	case "jp", "ja":
		return "jp", nil
	default:
		return "", apperr.Invalid("lang", "只支持 zh、en、jp")
	}
}

func (s *Service) Localize(ctx context.Context, inputs []Input, rawLanguage string) (map[int64]Localized, error) {
	lang, err := ParseLanguage(rawLanguage)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]Localized, len(inputs))
	if len(inputs) == 0 {
		return out, nil
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(inputs))
	status := "disabled"
	if settings.Enabled {
		status = "pending"
	}
	for _, in := range inputs {
		ids = append(ids, in.ID)
		out[in.ID] = Localized{BodyHTML: in.BodyHTML, Metadata: Metadata{RequestedLanguage: lang, Language: "und", SourceLanguage: "und", TranslationStatus: status}}
	}
	if !settings.Enabled {
		return out, nil
	}
	if err := s.store.QueueCommentTranslations(ctx, ids); err != nil {
		return nil, err
	}
	records, err := s.store.GetCommentTranslations(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, r := range records {
		v := out[r.CommentID]
		// Never combine a freshly fetched translation with an older comment snapshot.
		if v.BodyHTML != r.SourceHTML {
			continue
		}
		if r.Status == "failed" {
			v.TranslationStatus = "failed"
		}
		if r.Status == "ready" {
			v.SourceLanguage = r.SourceLanguage
			if r.SourceLanguage == lang {
				v.Language = lang
				v.TranslationStatus = "original"
			} else if body, ok := r.Bodies[lang]; ok {
				v.BodyHTML = body
				v.Language = lang
				v.TranslationStatus = "translated"
				v.IsMachineTranslated = true
			}
		}
		out[r.CommentID] = v
	}
	return out, nil
}

// RunOnce leases a single job, calls AI outside a transaction, and fences completion by lease token.
func (s *Service) RunOnce(ctx context.Context) (bool, error) {
	token := make([]byte, 16)
	if _, err := rand.Read(token); err != nil {
		return false, err
	}
	var job *store.CommentTranslation
	var cfg ClientConfig
	var configErr error
	err := s.store.Tx(ctx, func(tx *store.Store) error {
		settings, err := tx.TranslationSettingsForShare(ctx)
		if err != nil || !settings.Enabled {
			return err
		}
		now := time.Now()
		job, err = tx.ClaimCommentTranslation(ctx, now, now.Add(75*time.Second), hex.EncodeToString(token))
		if err != nil || job == nil {
			return err
		}
		cfg = ClientConfig{BaseURL: settings.BaseURL, Model: settings.Model}
		cfg.APIKey, configErr = s.decrypt(settings.EncryptedAPIKey)
		return nil
	})
	if err != nil || job == nil {
		return false, err
	}
	var bodies map[string]string
	var source string
	err = configErr
	if err == nil {
		bodies, source, err = s.translateJob(ctx, *job, cfg)
	}
	if err != nil {
		// Provider error text may contain credentials or echoed comments; do not persist or log it.
		backoff := time.Minute * time.Duration(1<<(job.Attempts-1))
		return true, s.store.FailCommentTranslation(ctx, *job, time.Now().Add(backoff))
	}
	_, err = s.store.FinishCommentTranslation(ctx, *job, source, bodies)
	return true, err
}

func (s *Service) translateJob(ctx context.Context, job store.CommentTranslation, cfg ClientConfig) (map[string]string, string, error) {
	client, err := NewClient(cfg)
	if err != nil {
		return nil, "", err
	}
	callCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	output, err := client.Translate(callCtx, job.SourceMD)
	if err != nil {
		return nil, "", err
	}
	bodies := make(map[string]string, 3)
	for _, lang := range []string{"zh", "en", "jp"} {
		html, err := markdown.Render(output.Translations[lang])
		if err != nil {
			return nil, "", err
		}
		bodies[lang] = html
	}
	return bodies, output.SourceLanguage, nil
}

func (s *Service) Run(ctx context.Context, log *slog.Logger) {
	for ctx.Err() == nil {
		worked, err := s.RunOnce(ctx)
		if err != nil && ctx.Err() == nil {
			log.Error("翻译后台任务暂时不可用")
		}
		if worked && err == nil {
			continue
		}
		timer := time.NewTimer(5 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
