package admin

import (
	"context"
	"errors"
	"github.com/senshinya/blog-comment/internal/apperr"
	"github.com/senshinya/blog-comment/internal/store"
	"github.com/senshinya/blog-comment/internal/translation"
	"strconv"
	"time"
)

func (s *Service) TranslationSettings(ctx context.Context, actor Actor) (translation.SettingsView, error) {
	if err := actor.requireOwner(); err != nil {
		return translation.SettingsView{}, err
	}
	if s.Translations == nil {
		return translation.SettingsView{}, errors.New("translation unavailable")
	}
	return s.Translations.Settings(ctx)
}

func (s *Service) SaveTranslationSettings(ctx context.Context, actor Actor, requestID string, input translation.SettingsInput) error {
	if err := actor.requireOwner(); err != nil {
		return err
	}
	if safeRequestID(requestID) == "" {
		return apperr.Invalid("request_id", "格式不正确")
	}
	if s.Translations == nil {
		return errors.New("translation unavailable")
	}
	return s.Translations.SaveSettings(ctx, actor.UserID, requestID, input)
}

func (s *Service) CheckTranslation(ctx context.Context, actor Actor, requestID string) (CheckResult, error) {
	if err := actor.requireOwner(); err != nil {
		return CheckResult{}, err
	}
	settings, err := s.TranslationSettings(ctx, actor)
	if err != nil {
		return CheckResult{}, err
	}
	result := CheckResult{Kind: CheckKind("translation"), Status: "unavailable", Code: "not_configured"}
	if settings.Enabled {
		checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := s.Translations.Check(checkCtx)
		cancel()
		result.Status = "ok"
		result.Code = ""
		if err != nil {
			result.Status = "failed"
			result.Code = "translation_check_failed"
			var apiError *translation.APIError
			if errors.As(err, &apiError) {
				result.Code = apiError.Code
			}
		}
	}
	result.CheckedAt = s.now()
	outcome := "succeeded"
	if result.Status != "ok" {
		outcome = "failed"
	}
	err = s.Store.InsertAdminAudit(ctx, store.AdminAudit{ActorUserID: actor.UserID, Action: "translation.check", ResourceType: "system", Outcome: outcome, RequestID: safeRequestID(requestID), Metadata: map[string]any{"status": result.Status, "code": result.Code}})
	return result, err
}

func (s *Service) RefreshCommentTranslation(ctx context.Context, actor Actor, commentID int64, requestID string) error {
	if err := actor.requireOwner(); err != nil {
		return err
	}
	if commentID <= 0 {
		return apperr.Invalid("id", "必须是正整数")
	}
	if safeRequestID(requestID) == "" {
		return apperr.Invalid("request_id", "格式不正确")
	}
	settings, err := s.TranslationSettings(ctx, actor)
	if err != nil {
		return err
	}
	if !settings.Enabled {
		return apperr.Invalid("translation", "请先在系统页配置并启用 AI 翻译")
	}
	resourceID := strconv.FormatInt(commentID, 10)
	return s.Store.Tx(ctx, func(tx *store.Store) error {
		if err := tx.RefreshCommentTranslation(ctx, commentID); err != nil {
			return err
		}
		return tx.InsertAdminAudit(ctx, store.AdminAudit{ActorUserID: actor.UserID, Action: "translation.refresh", ResourceType: "comment", ResourceID: &resourceID, Outcome: "succeeded", RequestID: requestID})
	})
}

func (s *Service) RefreshAllCommentTranslations(ctx context.Context, actor Actor, requestID string) (int64, error) {
	if err := actor.requireOwner(); err != nil {
		return 0, err
	}
	if safeRequestID(requestID) == "" {
		return 0, apperr.Invalid("request_id", "格式不正确")
	}
	var count int64
	err := s.Store.Tx(ctx, func(tx *store.Store) error {
		settings, err := tx.TranslationSettingsForShare(ctx)
		if err != nil {
			return err
		}
		if !settings.Enabled {
			return apperr.Invalid("translation", "请先在系统页配置并启用 AI 翻译")
		}
		count, err = tx.RefreshAllCommentTranslations(ctx)
		if err != nil {
			return err
		}
		return tx.InsertAdminAudit(ctx, store.AdminAudit{ActorUserID: actor.UserID, Action: "translation.refresh_all", ResourceType: "system", Outcome: "succeeded", RequestID: requestID, Metadata: map[string]any{"queued_count": count}})
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}
