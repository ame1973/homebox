package embedding_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"testing"

	"homebox/internal/embedding"
)

func rankVector(t testing.TB, id string, values []float32) embedding.Vector {
	t.Helper()
	claim := binding()
	claim.Model.Dimension = len(values)
	if id == "" {
		claim.Source = embedding.Source{Kind: embedding.SourceQuery}
	} else {
		claim.Source = embedding.Source{Kind: embedding.SourceMedia, MediaID: id, SHA256: strings.Repeat("b", 64)}
	}
	vector, err := embedding.New(claim, claim, values)
	if err != nil {
		t.Fatal(err)
	}
	return vector
}

func TestRankReturnsBoundedCosineOrderWithDeterministicExactIdentities(t *testing.T) {
	query := rankVector(t, "", []float32{1, 0})
	candidates := []embedding.Vector{
		rankVector(t, "a", []float32{0.6, 0.8}),
		rankVector(t, "a\x00", []float32{1, 0}),
		rankVector(t, "a/", []float32{-1, 0}),
		rankVector(t, "z", []float32{0, 1}),
		rankVector(t, "家", []float32{1, 0}),
		rankVector(t, "😀", []float32{0.8, 0.6}),
	}
	matches, err := embedding.Rank(context.Background(), query, candidates, 4)
	if err != nil || len(matches) != 4 {
		t.Fatalf("rank failed or returned the wrong limit: %v, %d", err, len(matches))
	}
	for i, want := range []struct {
		id    string
		score float64
	}{{"a\x00", 1}, {"家", 1}, {"😀", 0.8}, {"a", 0.6}} {
		got := matches[i]
		if got.Source.Kind != embedding.SourceMedia || got.Source.MediaID != want.id || got.Source.SHA256 != strings.Repeat("b", 64) || math.Abs(got.Score-want.score) > 1e-7 {
			t.Fatalf("match %d lost score or source: %+v", i, got)
		}
	}
	matches[0].Source.MediaID = "changed"
	if candidates[1].Binding().Source.MediaID != "a\x00" {
		t.Fatal("returned results changed an input vector")
	}
	all, err := embedding.Rank(context.Background(), query, candidates, 50)
	if err != nil || len(all) != len(candidates) || all[len(all)-1].Score != -1 {
		t.Fatalf("rank did not retain negative scores: %+v, %v", all, err)
	}
	empty, err := embedding.Rank(context.Background(), query, nil, 1)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty candidate input must have an explicit empty result: %+v, %v", empty, err)
	}
}

func TestRankScansTwentyThousandCandidatesAndKeepsStableTopFifty(t *testing.T) {
	query := rankVector(t, "", []float32{1, 0})
	candidates := make([]embedding.Vector, 20_000)
	for i := range candidates {
		value := []float32{0, 1}
		if i >= 19_900 {
			value = []float32{1, 0}
		}
		candidates[i] = rankVector(t, fmt.Sprintf("media-%08d", i), value)
	}
	matches, err := embedding.Rank(context.Background(), query, candidates, 50)
	if err != nil || len(matches) != 50 {
		t.Fatalf("large candidate scope failed: %d, %v", len(matches), err)
	}
	for i, match := range matches {
		if match.Source.MediaID != fmt.Sprintf("media-%08d", 19_900+i) || match.Score != 1 {
			t.Fatalf("incorrect late winner at %d: %+v", i, match)
		}
	}
}

func TestRankSupportsConcurrentReadOnlyCalls(t *testing.T) {
	query := rankVector(t, "", []float32{1, 0})
	candidates := []embedding.Vector{rankVector(t, "a", []float32{0, 1}), rankVector(t, "b", []float32{1, 0})}
	var workers sync.WaitGroup
	for i := 0; i < 8; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for j := 0; j < 100; j++ {
				matches, err := embedding.Rank(context.Background(), query, candidates, 1)
				if err != nil || len(matches) != 1 || matches[0].Source.MediaID != "b" {
					t.Error("concurrent read changed ranking")
					return
				}
			}
		}()
	}
	workers.Wait()
}

func TestRankAllowsMediaQueriesWithoutSilentlyRemovingTheirOwnMatch(t *testing.T) {
	query := rankVector(t, "same", []float32{1, 0})
	candidates := []embedding.Vector{rankVector(t, "another", []float32{0, 1}), query}
	matches, err := embedding.Rank(context.Background(), query, candidates, 2)
	if err != nil || len(matches) != 2 || matches[0].Source.MediaID != "same" || matches[0].Score != 1 {
		t.Fatalf("the caller-owned query source was silently removed: %+v, %v", matches, err)
	}
}

func TestRankRejectsInvalidInputAndNeverReturnsAPartialResult(t *testing.T) {
	query := rankVector(t, "", []float32{1, 0})
	a := rankVector(t, "a", []float32{1, 0})
	b := rankVector(t, "b", []float32{0, 1})
	other := binding()
	other.Model.Dimension = 2
	other.Model.PreprocessVersion = "other-preprocessing"
	other.Source.MediaID = "z"
	incompatible, err := embedding.New(other, other, []float32{1, 0})
	if err != nil {
		t.Fatal(err)
	}
	queryCandidate := rankVector(t, "", []float32{1, 0})
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, test := range []struct {
		name       string
		ctx        context.Context
		query      embedding.Vector
		candidates []embedding.Vector
		limit      int
		want       error
	}{
		{"nil context", nil, query, []embedding.Vector{a}, 1, embedding.ErrInvalidRanking},
		{"cancelled", cancelled, query, []embedding.Vector{a}, 1, context.Canceled},
		{"zero query", context.Background(), embedding.Vector{}, nil, 1, embedding.ErrInvalidVector},
		{"zero limit", context.Background(), query, nil, 0, embedding.ErrInvalidRanking},
		{"negative limit", context.Background(), query, nil, -1, embedding.ErrInvalidRanking},
		{"excessive limit", context.Background(), query, nil, 51, embedding.ErrInvalidRanking},
		{"duplicate after first result", context.Background(), query, []embedding.Vector{a, b, b}, 1, embedding.ErrInvalidRanking},
		{"out of byte order", context.Background(), query, []embedding.Vector{b, a}, 1, embedding.ErrInvalidRanking},
		{"incompatible after first result", context.Background(), query, []embedding.Vector{a, incompatible}, 1, embedding.ErrIncompatibleModel},
		{"zero candidate after first result", context.Background(), query, []embedding.Vector{a, {}}, 1, embedding.ErrInvalidVector},
		{"query masquerading as media", context.Background(), query, []embedding.Vector{a, queryCandidate}, 1, embedding.ErrInvalidRanking},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := embedding.Rank(test.ctx, test.query, test.candidates, test.limit)
			if !errors.Is(err, test.want) || got != nil {
				t.Fatalf("failure must withhold every match: %+v, %v", got, err)
			}
		})
	}
}

type cancelOnCheck struct {
	context.Context
	checks int
	at     int
}

func (ctx *cancelOnCheck) Err() error {
	ctx.checks++
	if ctx.checks >= ctx.at {
		return context.Canceled
	}
	return nil
}

func TestRankCancellationWithholdsCandidatesAndFinalResults(t *testing.T) {
	query := rankVector(t, "", []float32{1, 0})
	candidates := []embedding.Vector{rankVector(t, "a", []float32{1, 0}), rankVector(t, "b", []float32{0, 1})}
	for _, at := range []int{1, 2, 3, 4} {
		ctx := &cancelOnCheck{Context: context.Background(), at: at}
		if got, err := embedding.Rank(ctx, query, candidates, 1); !errors.Is(err, context.Canceled) || got != nil {
			t.Fatalf("cancellation on check %d returned partial data: %+v, %v", at, got, err)
		}
	}
}

func FuzzRankMatchesCompleteSortedReference(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 1, 0}, uint8(3))
	f.Add([]byte{}, uint8(50))
	f.Fuzz(func(t *testing.T, input []byte, rawLimit uint8) {
		if len(input) > 200 {
			t.Skip()
		}
		query := rankVector(t, "", []float32{1, 0})
		choices := [][]float32{{1, 0}, {0, 1}, {-1, 0}, {0.6, 0.8}}
		candidates := make([]embedding.Vector, 0, len(input))
		reference := make([]embedding.RankedMedia, 0, len(input))
		for index, value := range input {
			id := fmt.Sprintf("%04d", index)
			vector := rankVector(t, id, choices[int(value)%len(choices)])
			candidates = append(candidates, vector)
			score, err := embedding.Cosine(query, vector)
			if err != nil {
				t.Fatal(err)
			}
			reference = append(reference, embedding.RankedMedia{Source: vector.Binding().Source, Score: score})
		}
		sort.Slice(reference, func(i, j int) bool {
			return reference[i].Score > reference[j].Score || reference[i].Score == reference[j].Score && reference[i].Source.MediaID < reference[j].Source.MediaID
		})
		limit := 1 + int(rawLimit)%50
		if len(reference) > limit {
			reference = reference[:limit]
		}
		got, err := embedding.Rank(context.Background(), query, candidates, limit)
		if err != nil || len(got) != len(reference) {
			t.Fatalf("incorrect ranked length: %d/%d, %v", len(got), len(reference), err)
		}
		for index := range got {
			if got[index] != reference[index] {
				t.Fatalf("rank differs from complete reference at %d: %+v != %+v", index, got[index], reference[index])
			}
		}
	})
}

func BenchmarkRankTwentyThousandImages(b *testing.B) {
	values := make([]float32, 512)
	values[0] = 1
	query := rankVector(b, "", values)
	candidates := make([]embedding.Vector, 20_000)
	for i := range candidates {
		candidates[i] = rankVector(b, fmt.Sprintf("media-%08d", i), values)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		results, err := embedding.Rank(context.Background(), query, candidates, 50)
		if err != nil || len(results) != 50 {
			b.Fatalf("rank failed: %v", err)
		}
	}
}
