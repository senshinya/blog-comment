package importer

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"unicode"
)

const (
	ImportPhaseMapping  = "mapping"
	ImportPhaseCategory = "category"
	ImportPhaseSummary  = "summary"

	ImportOutcomeMapped    = "mapped"
	ImportOutcomeSkipped   = "skipped"
	ImportOutcomeCompleted = "completed"

	MaxImportMappingRecords = 500
	MaxImportProgressBytes  = 60 * 1024
	MaxImportCategoryRunes  = 128
	MaxImportTitleRunes     = 200
	MaxImportPageKeyRunes   = 2048
)

// ImportProgress is the bounded, persistence-safe view of one import event.
type ImportProgress struct {
	Phase            string   `json:"phase"`
	Category         string   `json:"category,omitempty"`
	DiscussionNumber int      `json:"discussion_number,omitempty"`
	Title            string   `json:"title,omitempty"`
	PageKey          string   `json:"page_key,omitempty"`
	Outcome          string   `json:"outcome"`
	Found            int      `json:"found,omitempty"`
	Mapped           int      `json:"mapped,omitempty"`
	Skipped          int      `json:"skipped,omitempty"`
	Summary          *Summary `json:"summary,omitempty"`
}

type Reporter interface {
	ReportImport(context.Context, ImportProgress) error
}

type ReporterFunc func(context.Context, ImportProgress) error

func (f ReporterFunc) ReportImport(ctx context.Context, progress ImportProgress) error {
	if f == nil {
		return nil
	}
	return f(ctx, progress)
}

// ImportProgressBuffer retains a bounded mapping history while preserving
// category completion records and the final summary for later persistence.
type ImportProgressBuffer struct {
	Mappings   []ImportProgress `json:"mappings,omitempty"`
	Categories []ImportProgress `json:"categories,omitempty"`
	Final      *ImportProgress  `json:"final,omitempty"`
	Omitted    int              `json:"omitted,omitempty"`
}

// Apply validates, sanitizes, snapshots and retains one progress event.
// It returns false for values outside the fixed phase/outcome allowlist.
func (b *ImportProgressBuffer) Apply(progress ImportProgress) bool {
	if b == nil {
		return false
	}
	progress, ok := normalizeImportProgress(progress)
	if !ok {
		return false
	}
	candidate := b.clone()
	switch progress.Phase {
	case ImportPhaseMapping:
		if candidate.Omitted == 0 && len(candidate.Mappings) < MaxImportMappingRecords {
			candidate.Mappings = append(candidate.Mappings, progress)
		} else if !incrementImportOmitted(&candidate) {
			return false
		}
	case ImportPhaseCategory:
		candidate.Categories = append(candidate.Categories, progress)
	case ImportPhaseSummary:
		final := progress
		candidate.Final = &final
	}
	fits := importProgressFits(candidate)
	for !fits && len(candidate.Mappings) > 0 {
		candidate.Mappings = candidate.Mappings[:len(candidate.Mappings)-1]
		if !incrementImportOmitted(&candidate) {
			return false
		}
		fits = importProgressFits(candidate)
	}
	if !fits {
		return false
	}
	*b = candidate
	return true
}

func incrementImportOmitted(progress *ImportProgressBuffer) bool {
	if progress.Omitted == math.MaxInt {
		return false
	}
	progress.Omitted++
	return true
}

func (b *ImportProgressBuffer) clone() ImportProgressBuffer {
	cloned := *b
	cloned.Mappings = append([]ImportProgress(nil), b.Mappings...)
	cloned.Categories = append([]ImportProgress(nil), b.Categories...)
	if b.Final != nil {
		final := *b.Final
		final.Summary = cloneSummary(b.Final.Summary)
		cloned.Final = &final
	}
	return cloned
}

func importProgressFits(progress ImportProgressBuffer) bool {
	// Reserve the field name, comma, and maximum decimal width up front so
	// future omitted-count increments can never make a previously valid buffer
	// exceed the persistence budget.
	progress.Omitted = int(^uint(0) >> 1)
	encoded, err := json.Marshal(progress)
	return err == nil && len(encoded) < MaxImportProgressBytes
}

func (b *ImportProgressBuffer) ReportImport(_ context.Context, progress ImportProgress) error {
	if !b.Apply(progress) {
		return errors.New("invalid import progress")
	}
	return nil
}

type reporterError struct {
	cause error
}

func (e *reporterError) Error() string { return "报告导入进度失败" }
func (e *reporterError) Is(target error) bool {
	return errors.Is(e.cause, target)
}

func reportImport(ctx context.Context, reporter Reporter, progress ImportProgress) error {
	if reporter == nil {
		return nil
	}
	progress, ok := normalizeImportProgress(progress)
	if !ok {
		return errors.New("导入进度包含无效的阶段或结果")
	}
	if err := reporter.ReportImport(ctx, progress); err != nil {
		return &reporterError{cause: err}
	}
	return nil
}

func normalizeImportProgress(progress ImportProgress) (ImportProgress, bool) {
	switch progress.Phase {
	case ImportPhaseMapping:
		if progress.Outcome != ImportOutcomeMapped && progress.Outcome != ImportOutcomeSkipped {
			return ImportProgress{}, false
		}
		progress.Category = sanitizeImportText(progress.Category, MaxImportCategoryRunes)
		progress.Title = sanitizeImportText(progress.Title, MaxImportTitleRunes)
		progress.PageKey = sanitizeImportText(progress.PageKey, MaxImportPageKeyRunes)
		progress.Found, progress.Mapped, progress.Skipped = 0, 0, 0
		progress.Summary = nil
	case ImportPhaseCategory:
		if progress.Outcome != ImportOutcomeCompleted {
			return ImportProgress{}, false
		}
		progress.Category = sanitizeImportText(progress.Category, MaxImportCategoryRunes)
		progress.DiscussionNumber = 0
		progress.Title, progress.PageKey = "", ""
		progress.Found = max(progress.Found, 0)
		progress.Mapped = max(progress.Mapped, 0)
		progress.Skipped = max(progress.Skipped, 0)
		progress.Summary = nil
	case ImportPhaseSummary:
		if progress.Outcome != ImportOutcomeCompleted || progress.Summary == nil {
			return ImportProgress{}, false
		}
		progress.Category, progress.Title, progress.PageKey = "", "", ""
		progress.DiscussionNumber = 0
		progress.Found, progress.Mapped, progress.Skipped = 0, 0, 0
		progress.Summary = cloneSummary(progress.Summary)
	default:
		return ImportProgress{}, false
	}
	return progress, true
}

func cloneSummary(source *Summary) *Summary {
	if source == nil {
		return nil
	}
	cloned := *source
	cloned.Categories = make([]CategorySummary, len(source.Categories))
	for index, category := range source.Categories {
		category.Name = sanitizeImportText(category.Name, MaxImportCategoryRunes)
		category.Found = max(category.Found, 0)
		category.Mapped = max(category.Mapped, 0)
		category.Skipped = max(category.Skipped, 0)
		cloned.Categories[index] = category
	}
	cloned.CommentsNew = max(cloned.CommentsNew, 0)
	cloned.CommentsExisting = max(cloned.CommentsExisting, 0)
	cloned.UsersNew = max(cloned.UsersNew, 0)
	cloned.EmailsPublic = max(cloned.EmailsPublic, 0)
	cloned.EmailsCommit = max(cloned.EmailsCommit, 0)
	cloned.EmailsNone = max(cloned.EmailsNone, 0)
	cloned.ReactionsNew = max(cloned.ReactionsNew, 0)
	return &cloned
}

func sanitizeImportText(value string, maxRunes int) string {
	value = strings.ToValidUTF8(value, "�")
	var result strings.Builder
	result.Grow(min(len(value), maxRunes))
	count := 0
	for _, r := range value {
		if count == maxRunes {
			break
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			r = ' '
		}
		result.WriteRune(r)
		count++
	}
	return result.String()
}
