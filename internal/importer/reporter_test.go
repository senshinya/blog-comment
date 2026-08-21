package importer_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/senshinya/blog-comment/internal/importer"
)

func TestReporterFuncCallsFunctionAndNilIsNoop(t *testing.T) {
	want := importer.ImportProgress{Phase: importer.ImportPhaseMapping, Outcome: importer.ImportOutcomeMapped}
	var got importer.ImportProgress
	reporter := importer.ReporterFunc(func(_ context.Context, progress importer.ImportProgress) error {
		got = progress
		return nil
	})
	require.NoError(t, reporter.ReportImport(context.Background(), want))
	assert.Equal(t, want, got)

	var nilReporter importer.ReporterFunc
	require.NoError(t, nilReporter.ReportImport(context.Background(), want))
}

func TestReporterBufferRetainsFiveHundredMappingsAndCountsOmitted(t *testing.T) {
	var buffer importer.ImportProgressBuffer
	const overflow = 37
	for i := 0; i < importer.MaxImportMappingRecords+overflow; i++ {
		assert.True(t, buffer.Apply(importer.ImportProgress{
			Phase:            importer.ImportPhaseMapping,
			Outcome:          importer.ImportOutcomeMapped,
			DiscussionNumber: i + 1,
			Title:            fmt.Sprintf("title-%03d", i),
			PageKey:          fmt.Sprintf("/posts/%03d", i),
		}))
	}
	assert.True(t, buffer.Apply(importer.ImportProgress{
		Phase: importer.ImportPhaseCategory, Outcome: importer.ImportOutcomeCompleted,
		Category: "Announcements", Found: 501, Mapped: 501,
	}))
	summary := &importer.Summary{Categories: []importer.CategorySummary{{Name: "Announcements", Found: 501, Mapped: 501}}}
	assert.True(t, buffer.Apply(importer.ImportProgress{
		Phase: importer.ImportPhaseSummary, Outcome: importer.ImportOutcomeCompleted, Summary: summary,
	}))

	require.Len(t, buffer.Mappings, importer.MaxImportMappingRecords)
	assert.Equal(t, 1, buffer.Mappings[0].DiscussionNumber)
	assert.Equal(t, importer.MaxImportMappingRecords, buffer.Mappings[len(buffer.Mappings)-1].DiscussionNumber)
	assert.Equal(t, overflow, buffer.Omitted)
	require.Len(t, buffer.Categories, 1)
	require.NotNil(t, buffer.Final)
	require.NotNil(t, buffer.Final.Summary)
	assert.Equal(t, 501, buffer.Final.Summary.Categories[0].Found)

	summary.Categories[0].Name = "mutated"
	assert.Equal(t, "Announcements", buffer.Final.Summary.Categories[0].Name, "Apply must retain a deep snapshot")
	raw, err := json.Marshal(buffer)
	require.NoError(t, err)
	assert.Less(t, len(raw), importer.MaxImportProgressBytes)
	assert.Less(t, importer.MaxImportProgressBytes, 65536)
}

func TestReporterBufferEnforcesJSONBudgetWithWorstCaseUTF8AndStableOrder(t *testing.T) {
	var buffer importer.ImportProgressBuffer
	category := strings.Repeat("😀", importer.MaxImportCategoryRunes)
	title := strings.Repeat("😀", importer.MaxImportTitleRunes)
	pageKey := strings.Repeat("😀", importer.MaxImportPageKeyRunes)
	for i := 1; i <= importer.MaxImportMappingRecords; i++ {
		assert.True(t, buffer.Apply(importer.ImportProgress{
			Phase: importer.ImportPhaseMapping, Outcome: importer.ImportOutcomeMapped,
			Category: category, DiscussionNumber: i, Title: title, PageKey: pageKey,
		}))
		raw, err := json.Marshal(buffer)
		require.NoError(t, err)
		assert.Less(t, len(raw), importer.MaxImportProgressBytes)
	}
	assert.True(t, buffer.Apply(importer.ImportProgress{
		Phase: importer.ImportPhaseCategory, Outcome: importer.ImportOutcomeCompleted,
		Category: category, Found: importer.MaxImportMappingRecords, Mapped: importer.MaxImportMappingRecords,
	}))
	assert.True(t, buffer.Apply(importer.ImportProgress{
		Phase: importer.ImportPhaseSummary, Outcome: importer.ImportOutcomeCompleted,
		Summary: &importer.Summary{Categories: []importer.CategorySummary{{
			Name: category, Found: importer.MaxImportMappingRecords, Mapped: importer.MaxImportMappingRecords,
		}}},
	}))

	raw, err := json.Marshal(buffer)
	require.NoError(t, err)
	assert.Less(t, len(raw), importer.MaxImportProgressBytes)
	assert.Less(t, importer.MaxImportProgressBytes, 65536)
	assert.Equal(t, importer.MaxImportMappingRecords, len(buffer.Mappings)+buffer.Omitted)
	for index, mapping := range buffer.Mappings {
		assert.Equal(t, index+1, mapping.DiscussionNumber, "retention must remain a stable prefix")
	}
	require.Len(t, buffer.Categories, 1)
	require.NotNil(t, buffer.Final)
}

func TestReporterBufferRejectsOversizedCategoryOrFinalWithoutMutation(t *testing.T) {
	var buffer importer.ImportProgressBuffer
	for i := 0; ; i++ {
		before, err := json.Marshal(buffer)
		require.NoError(t, err)
		accepted := buffer.Apply(importer.ImportProgress{
			Phase: importer.ImportPhaseCategory, Outcome: importer.ImportOutcomeCompleted,
			Category: strings.Repeat("😀", importer.MaxImportCategoryRunes), Found: i,
		})
		if accepted {
			continue
		}
		after, err := json.Marshal(buffer)
		require.NoError(t, err)
		assert.Equal(t, before, after, "a rejected category must leave the buffer unchanged")
		break
	}

	before, err := json.Marshal(buffer)
	require.NoError(t, err)
	tooManyCategories := make([]importer.CategorySummary, 10_000)
	for index := range tooManyCategories {
		tooManyCategories[index].Name = strings.Repeat("😀", importer.MaxImportCategoryRunes)
	}
	assert.False(t, buffer.Apply(importer.ImportProgress{
		Phase: importer.ImportPhaseSummary, Outcome: importer.ImportOutcomeCompleted,
		Summary: &importer.Summary{Categories: tooManyCategories},
	}))
	after, err := json.Marshal(buffer)
	require.NoError(t, err)
	assert.Equal(t, before, after, "a rejected final summary must leave the buffer unchanged")
	assert.Less(t, len(after), importer.MaxImportProgressBytes)
}

func TestReporterBufferReservesOmittedWidthAcrossDigitBoundaries(t *testing.T) {
	for _, start := range []int{0, 9, 99} {
		t.Run(fmt.Sprintf("%d_to_%d", start, start+1), func(t *testing.T) {
			buffer := importProgressAtOmittedCount(t, start)
			actualBefore, err := json.Marshal(buffer)
			require.NoError(t, err)
			reservedBefore := reservedImportProgressJSON(t, buffer)
			assert.Less(t, len(actualBefore), importer.MaxImportProgressBytes)
			assert.Less(t, len(reservedBefore), importer.MaxImportProgressBytes,
				"every successful Apply must reserve the maximum omitted encoding width")

			assert.True(t, buffer.Apply(importer.ImportProgress{
				Phase: importer.ImportPhaseMapping, Outcome: importer.ImportOutcomeMapped,
				Category:         strings.Repeat("😀", importer.MaxImportCategoryRunes),
				DiscussionNumber: 1,
				Title:            strings.Repeat("😀", importer.MaxImportTitleRunes),
				PageKey:          strings.Repeat("😀", importer.MaxImportPageKeyRunes),
			}))
			assert.Equal(t, start+1, buffer.Omitted)
			actualAfter, err := json.Marshal(buffer)
			require.NoError(t, err)
			reservedAfter := reservedImportProgressJSON(t, buffer)
			assert.Less(t, len(actualAfter), importer.MaxImportProgressBytes)
			assert.Less(t, len(reservedAfter), importer.MaxImportProgressBytes)
		})
	}
}

func TestReporterBufferReviewerExactNineToTenRegression(t *testing.T) {
	var buffer importer.ImportProgressBuffer
	for i := 0; i < 9; i++ {
		require.True(t, buffer.Apply(importer.ImportProgress{
			Phase: importer.ImportPhaseMapping, Outcome: importer.ImportOutcomeMapped,
			Title: strings.Repeat("x", importer.MaxImportTitleRunes),
		}))
	}
	for i := 0; i < 331; i++ {
		require.True(t, buffer.Apply(importer.ImportProgress{
			Phase: importer.ImportPhaseCategory, Outcome: importer.ImportOutcomeCompleted,
			Category: strings.Repeat("x", importer.MaxImportCategoryRunes),
		}))
	}
	before, err := json.Marshal(buffer)
	require.NoError(t, err)
	candidate := buffer
	candidate.Categories = append(append([]importer.ImportProgress(nil), buffer.Categories...), importer.ImportProgress{
		Phase: importer.ImportPhaseCategory, Outcome: importer.ImportOutcomeCompleted,
		Category: strings.Repeat("x", 119),
	})
	candidateJSON, err := json.Marshal(candidate)
	require.NoError(t, err)
	assert.Len(t, candidateJSON, 61_439)
	assert.GreaterOrEqual(t, len(reservedImportProgressJSON(t, candidate)), importer.MaxImportProgressBytes)

	assert.False(t, buffer.Apply(importer.ImportProgress{
		Phase: importer.ImportPhaseCategory, Outcome: importer.ImportOutcomeCompleted,
		Category: strings.Repeat("x", 119),
	}), "a category that consumes the omitted-width reserve must be rejected")
	after, err := json.Marshal(buffer)
	require.NoError(t, err)
	assert.Equal(t, before, after, "a rejected category must leave the buffer unchanged")
	assert.Empty(t, buffer.Mappings)
	assert.Equal(t, 9, buffer.Omitted)
	assert.Less(t, len(after), importer.MaxImportProgressBytes)
	assert.Less(t, len(reservedImportProgressJSON(t, buffer)), importer.MaxImportProgressBytes)

	assert.True(t, buffer.Apply(importer.ImportProgress{
		Phase: importer.ImportPhaseMapping, Outcome: importer.ImportOutcomeMapped,
	}))
	assert.Equal(t, 10, buffer.Omitted)
	actual, err := json.Marshal(buffer)
	require.NoError(t, err)
	assert.Less(t, len(actual), importer.MaxImportProgressBytes)
	assert.Less(t, len(reservedImportProgressJSON(t, buffer)), importer.MaxImportProgressBytes)
}

func TestReporterBufferRejectsCandidateThatCannotReserveOmittedEncoding(t *testing.T) {
	const targetActualBytes = 61_439
	incoming := importer.ImportProgress{
		Phase: importer.ImportPhaseCategory, Outcome: importer.ImportOutcomeCompleted,
	}
	candidate := importer.ImportProgressBuffer{Categories: []importer.ImportProgress{
		{Phase: importer.ImportPhaseCategory, Outcome: importer.ImportOutcomeCompleted},
		incoming,
	}}
	emptySize, err := json.Marshal(candidate)
	require.NoError(t, err)
	candidate.Categories[0].Category = "x"
	oneByteSize, err := json.Marshal(candidate)
	require.NoError(t, err)
	categoryFieldOverhead := len(oneByteSize) - len(emptySize) - 1
	candidate.Categories[0].Category = strings.Repeat("x", targetActualBytes-len(emptySize)-categoryFieldOverhead)
	actualCandidate, err := json.Marshal(candidate)
	require.NoError(t, err)
	assert.Len(t, actualCandidate, targetActualBytes)
	assert.GreaterOrEqual(t, len(reservedImportProgressJSON(t, candidate)), importer.MaxImportProgressBytes)

	buffer := importer.ImportProgressBuffer{Categories: candidate.Categories[:1]}
	before, err := json.Marshal(buffer)
	require.NoError(t, err)
	assert.False(t, buffer.Apply(incoming), "Apply must reject a state that leaves no room for omitted growth")
	after, err := json.Marshal(buffer)
	require.NoError(t, err)
	assert.Equal(t, before, after)
}

func TestReporterBufferRejectsOmittedOverflowWithoutMutation(t *testing.T) {
	buffer := importProgressAtOmittedOverflowEdge(t)
	before, err := json.Marshal(buffer)
	require.NoError(t, err)
	require.Len(t, before, 61_439)
	require.Equal(t, math.MaxInt, buffer.Omitted)

	accepted := buffer.Apply(importer.ImportProgress{
		Phase: importer.ImportPhaseMapping, Outcome: importer.ImportOutcomeMapped,
	})
	after, err := json.Marshal(buffer)
	require.NoError(t, err)
	assert.False(t, accepted)
	assert.Equal(t, math.MaxInt, buffer.Omitted)
	assert.Equal(t, before, after, "omitted overflow must leave the buffer byte-identical")
	assert.Less(t, len(after), importer.MaxImportProgressBytes)
}

func TestReporterBufferAllowsLastOmittedIncrementThenRejectsWithRollback(t *testing.T) {
	buffer := importProgressAtOmittedOverflowEdge(t)
	buffer.Omitted = math.MaxInt - 1

	assert.True(t, buffer.Apply(importer.ImportProgress{
		Phase: importer.ImportPhaseMapping, Outcome: importer.ImportOutcomeMapped,
	}))
	assert.Equal(t, math.MaxInt, buffer.Omitted)
	actual, err := json.Marshal(buffer)
	require.NoError(t, err)
	assert.Less(t, len(actual), importer.MaxImportProgressBytes)
	assert.Less(t, len(reservedImportProgressJSON(t, buffer)), importer.MaxImportProgressBytes)

	before, err := json.Marshal(buffer)
	require.NoError(t, err)
	assert.False(t, buffer.Apply(importer.ImportProgress{
		Phase: importer.ImportPhaseMapping, Outcome: importer.ImportOutcomeMapped,
	}))
	after, err := json.Marshal(buffer)
	require.NoError(t, err)
	assert.Equal(t, math.MaxInt, buffer.Omitted)
	assert.Equal(t, before, after)
}

func TestReporterBufferRejectsOmittedOverflowWhileEvictingMapping(t *testing.T) {
	buffer, incoming := importProgressBeforeMappingEviction(t)
	buffer.Omitted = math.MaxInt
	before, err := json.Marshal(buffer)
	require.NoError(t, err)
	require.NotEmpty(t, buffer.Mappings)
	require.Less(t, len(before), importer.MaxImportProgressBytes)

	assert.False(t, buffer.Apply(incoming))
	after, err := json.Marshal(buffer)
	require.NoError(t, err)
	assert.Equal(t, math.MaxInt, buffer.Omitted)
	assert.Equal(t, before, after, "failed eviction accounting must roll back the candidate")
}

func TestReporterBufferSanitizesAndBoundsPersistedFields(t *testing.T) {
	invalidUTF8 := string([]byte{'a', 0xff, 'b'})
	var buffer importer.ImportProgressBuffer
	assert.True(t, buffer.Apply(importer.ImportProgress{
		Phase:            importer.ImportPhaseMapping,
		Outcome:          importer.ImportOutcomeSkipped,
		Category:         "Cat\n\x00\u2028\u2029" + strings.Repeat("界", importer.MaxImportCategoryRunes),
		DiscussionNumber: 7,
		Title:            invalidUTF8 + "\x1b" + strings.Repeat("界", importer.MaxImportTitleRunes),
		PageKey:          "/" + strings.Repeat("界", importer.MaxImportPageKeyRunes),
	}))

	require.Len(t, buffer.Mappings, 1)
	got := buffer.Mappings[0]
	for _, value := range []string{got.Category, got.Title, got.PageKey} {
		assert.True(t, utf8.ValidString(value))
		assert.Equal(t, -1, strings.IndexFunc(value, func(r rune) bool {
			return unicode.IsControl(r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r)
		}))
	}
	assert.LessOrEqual(t, utf8.RuneCountInString(got.Category), importer.MaxImportCategoryRunes)
	assert.LessOrEqual(t, utf8.RuneCountInString(got.Title), importer.MaxImportTitleRunes)
	assert.LessOrEqual(t, utf8.RuneCountInString(got.PageKey), importer.MaxImportPageKeyRunes)
	assert.Equal(t, strings.Repeat("界", importer.MaxImportTitleRunes),
		bufferedTitle(t, strings.Repeat("界", importer.MaxImportTitleRunes)))
}

func TestReporterBufferRejectsUnknownPhaseAndOutcome(t *testing.T) {
	var buffer importer.ImportProgressBuffer
	assert.False(t, buffer.Apply(importer.ImportProgress{Phase: "body", Outcome: importer.ImportOutcomeMapped}))
	assert.False(t, buffer.Apply(importer.ImportProgress{Phase: importer.ImportPhaseMapping, Outcome: "remote error"}))
	assert.Empty(t, buffer.Mappings)
	assert.Empty(t, buffer.Categories)
	assert.Nil(t, buffer.Final)
}

func bufferedTitle(t *testing.T, title string) string {
	t.Helper()
	var buffer importer.ImportProgressBuffer
	require.True(t, buffer.Apply(importer.ImportProgress{
		Phase: importer.ImportPhaseMapping, Outcome: importer.ImportOutcomeMapped, Title: title,
	}))
	require.Len(t, buffer.Mappings, 1)
	return buffer.Mappings[0].Title
}

func importProgressAtOmittedCount(t *testing.T, omitted int) importer.ImportProgressBuffer {
	t.Helper()
	var buffer importer.ImportProgressBuffer
	for i := 0; i < importer.MaxImportMappingRecords+omitted; i++ {
		require.True(t, buffer.Apply(importer.ImportProgress{
			Phase: importer.ImportPhaseMapping, Outcome: importer.ImportOutcomeMapped,
		}))
	}
	require.Len(t, buffer.Mappings, importer.MaxImportMappingRecords)
	require.Equal(t, omitted, buffer.Omitted)
	return buffer
}

func reservedImportProgressJSON(t *testing.T, buffer importer.ImportProgressBuffer) []byte {
	t.Helper()
	buffer.Omitted = int(^uint(0) >> 1)
	raw, err := json.Marshal(buffer)
	require.NoError(t, err)
	return raw
}

func importProgressAtOmittedOverflowEdge(t *testing.T) importer.ImportProgressBuffer {
	t.Helper()
	var buffer importer.ImportProgressBuffer
	for i := 0; i < 331; i++ {
		require.True(t, buffer.Apply(importer.ImportProgress{
			Phase: importer.ImportPhaseCategory, Outcome: importer.ImportOutcomeCompleted,
			Category: strings.Repeat("x", importer.MaxImportCategoryRunes),
		}))
	}
	require.True(t, buffer.Apply(importer.ImportProgress{
		Phase: importer.ImportPhaseCategory, Outcome: importer.ImportOutcomeCompleted,
		Category: strings.Repeat("x", 101),
	}))
	buffer.Omitted = math.MaxInt
	return buffer
}

func importProgressBeforeMappingEviction(t *testing.T) (importer.ImportProgressBuffer, importer.ImportProgress) {
	t.Helper()
	var buffer importer.ImportProgressBuffer
	require.True(t, buffer.Apply(importer.ImportProgress{
		Phase: importer.ImportPhaseMapping, Outcome: importer.ImportOutcomeMapped,
		Category: strings.Repeat("😀", importer.MaxImportCategoryRunes),
		Title:    strings.Repeat("😀", importer.MaxImportTitleRunes),
		PageKey:  strings.Repeat("😀", importer.MaxImportPageKeyRunes),
	}))
	incoming := importer.ImportProgress{
		Phase: importer.ImportPhaseCategory, Outcome: importer.ImportOutcomeCompleted,
		Category: strings.Repeat("😀", importer.MaxImportCategoryRunes),
	}
	for attempts := 0; attempts < 10_000; attempts++ {
		before := buffer
		before.Mappings = append([]importer.ImportProgress(nil), buffer.Mappings...)
		before.Categories = append([]importer.ImportProgress(nil), buffer.Categories...)
		if buffer.Apply(incoming) && buffer.Omitted > before.Omitted {
			return before, incoming
		}
	}
	require.FailNow(t, "mapping was never evicted by the byte budget")
	return importer.ImportProgressBuffer{}, importer.ImportProgress{}
}
