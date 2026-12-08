package embedding

import (
	"context"
	"errors"
	"sort"
)

const MaxRankedMedia = 50

var ErrInvalidRanking = errors.New("invalid embedding ranking request")

// RankedMedia retains a candidate's source claim and its exact cosine score.
// Neither the claim nor the score establishes identity or source provenance.
type RankedMedia struct {
	Source Source
	Score  float64
}

// Rank returns at most limit Media vectors in descending cosine order. Candidates
// must be uniquely ordered by exact UTF-8 Media ID bytes and constructed with
// independently checked bindings. The caller separately owns scope and coverage.
// A retained Media vector is also allowed as the query and is not automatically
// excluded. All candidates are validated even when the result limit is reached.
//
// The caller must keep the candidate slice unchanged during this call and verify
// actual model, source and image bytes independently. Only result memory is bounded
// here; the caller owns the source slice and its candidate/memory budget. No
// threshold, catalog coverage, item ownership or identity probability is inferred.
// Cancellation or any invalid candidate returns no partial result.
func Rank(ctx context.Context, query Vector, candidates []Vector, limit int) ([]RankedMedia, error) {
	if ctx == nil || limit < 1 || limit > MaxRankedMedia {
		return nil, ErrInvalidRanking
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !query.valid() {
		return nil, ErrInvalidVector
	}

	best := make([]RankedMedia, 0, min(limit, len(candidates)))
	var previous string
	for index, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !candidate.valid() {
			return nil, ErrInvalidVector
		}
		source := candidate.binding.Source
		if source.Kind != SourceMedia || index > 0 && source.MediaID <= previous {
			return nil, ErrInvalidRanking
		}
		previous = source.MediaID
		score, err := Cosine(query, candidate)
		if err != nil {
			return nil, err
		}
		position := sort.Search(len(best), func(i int) bool {
			return best[i].Score < score || best[i].Score == score && best[i].Source.MediaID > source.MediaID
		})
		if position >= limit {
			continue
		}
		if len(best) < limit {
			best = append(best, RankedMedia{})
		}
		copy(best[position+1:], best[position:])
		best[position] = RankedMedia{Source: source, Score: score}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return best, nil
}
