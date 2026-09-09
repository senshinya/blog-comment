package comment

import (
	"context"
	"github.com/senshinya/blog-comment/internal/translation"
)

// LocalizeComments only replaces display HTML; editable Markdown stays in its original language.
func (s *Service) LocalizeComments(ctx context.Context, comments []*CommentView, language string) error {
	inputs := make([]translation.Input, 0, len(comments))
	for _, c := range comments {
		if !c.Deleted {
			inputs = append(inputs, translation.Input{ID: c.ID, BodyHTML: c.BodyHTML})
		}
	}
	localized, err := translation.NewService(s.store, s.avatarKey).Localize(ctx, inputs, language)
	if err != nil {
		return err
	}
	for _, c := range comments {
		if v, ok := localized[c.ID]; ok && !c.Deleted {
			c.BodyHTML = v.BodyHTML
			c.Metadata = v.Metadata
		}
	}
	return nil
}

func (s *Service) LocalizeRecent(ctx context.Context, comments []RecentCommentView, language string) error {
	inputs := make([]translation.Input, 0, len(comments))
	for _, c := range comments {
		inputs = append(inputs, translation.Input{ID: c.ID, BodyHTML: c.BodyHTML})
	}
	localized, err := translation.NewService(s.store, s.avatarKey).Localize(ctx, inputs, language)
	if err != nil {
		return err
	}
	for i := range comments {
		if v, ok := localized[comments[i].ID]; ok {
			comments[i].BodyHTML = v.BodyHTML
			comments[i].Metadata = v.Metadata
		}
	}
	return nil
}
