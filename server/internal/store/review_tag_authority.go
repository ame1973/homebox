package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// ReviewTagProof identifies one explicitly reviewed existing Tag.
type ReviewTagProof struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Revision int64  `json:"revision"`
}

func validReviewTagProof(proof ReviewTagProof) bool {
	return validDomainID(proof.ID) && authString(proof.Name, 1, 200) && proof.Revision >= 1 && proof.Revision <= maxSafeInteger
}

type reviewTagSelection struct {
	tag                Tag
	identity           string
	membershipRevision sql.NullInt64
	previouslyAssigned bool
}

// Read the actual target and independent retained pair counter. An absent pair
// may be created only when no inconsistent current projection exists.
func readReviewTagTarget(ctx context.Context, tx *sql.Tx, dataset syncDataset, itemID string, tags []reviewTagAuthority, proof ReviewTagProof) (reviewTagSelection, error) {
	if !validReviewTagProof(proof) {
		return reviewTagSelection{}, ErrDomainInput
	}
	tag, err := loadTag(ctx, tx, proof.ID)
	if err != nil {
		return reviewTagSelection{}, err
	}
	if tag.Name != proof.Name || tag.Revision != proof.Revision {
		return reviewTagSelection{}, ErrRevisionConflict
	}
	if err = verifySyncTaxonomyCoverageEntry(ctx, tx, "tag", tag.ID); err != nil {
		return reviewTagSelection{}, err
	}
	current, present, err := readSyncBackfillCurrent(ctx, tx, "tag", tag.ID)
	if err != nil {
		return reviewTagSelection{}, err
	}
	if !present || current.revision != tag.Revision {
		return reviewTagSelection{}, ErrDomainState
	}
	tagCounter, err := readSyncClassificationCounter(ctx, tx, dataset, "tag", tag.ID)
	if err != nil {
		return reviewTagSelection{}, err
	}
	if !tagCounter.Valid || tagCounter.Int64 != tag.Revision {
		return reviewTagSelection{}, ErrDomainState
	}
	selection := reviewTagSelection{tag: tag, identity: projectionPair(itemID, tag.ID)}
	selection.membershipRevision, err = readSyncClassificationCounter(ctx, tx, dataset, "item_tag", selection.identity)
	if err != nil {
		return reviewTagSelection{}, err
	}
	for _, existing := range tags {
		if existing.tag.ID != tag.ID {
			continue
		}
		if existing.tag != tag || !existing.tagPresent || existing.tagCurrent != current ||
			!selection.membershipRevision.Valid || selection.membershipRevision.Int64 != existing.membershipRevision {
			return reviewTagSelection{}, ErrDomainState
		}
		selection.previouslyAssigned = true
		return selection, nil
	}
	if len(tags) >= maxItemTags {
		return reviewTagSelection{}, ErrDomainInput
	}
	if _, exists, err := readSyncBackfillCurrent(ctx, tx, "item_tag", selection.identity); err != nil {
		return reviewTagSelection{}, err
	} else if exists {
		return reviewTagSelection{}, ErrDomainState
	}
	return selection, nil
}

// A new membership advances its own retained counter and the Tag aggregate once.
func addReviewedTag(m *mutationTx, itemID string, tags []reviewTagAuthority, selection reviewTagSelection, instant string) ([]reviewTagAuthority, error) {
	if selection.previouslyAssigned {
		return slices.Clone(tags), nil
	}
	if err := requireDomainRow(m.tx.ExecContext(m.ctx, "INSERT INTO item_tags(item_id,tag_id) VALUES(?,?)", itemID, selection.tag.ID)); err != nil {
		return nil, err
	}
	linkRevision, err := m.touch("item_tag", selection.identity, false)
	if err != nil {
		return nil, err
	}
	expectedLink := int64(1)
	if selection.membershipRevision.Valid {
		expectedLink = selection.membershipRevision.Int64 + 1
	}
	if linkRevision != expectedLink {
		return nil, ErrDomainState
	}
	tagRevision, err := m.touch("tag", selection.tag.ID, false)
	if err != nil {
		return nil, err
	}
	if tagRevision != selection.tag.Revision+1 {
		return nil, ErrDomainState
	}
	tagPayload, err := json.Marshal(selection.tag.TagData)
	if err != nil {
		return nil, err
	}
	linkPayload, err := json.Marshal(struct {
		ItemID string `json:"item_id"`
		TagID  string `json:"tag_id"`
	}{itemID, selection.tag.ID})
	if err != nil {
		return nil, err
	}
	tag := selection.tag
	tag.Revision = tagRevision
	result := append(slices.Clone(tags), reviewTagAuthority{
		tag: tag, membershipRevision: linkRevision, tagPresent: true, linkPresent: true,
		tagCurrent:  syncBackfillCurrent{revision: tagRevision, payload: string(tagPayload), updated: instant},
		linkCurrent: syncBackfillCurrent{revision: linkRevision, payload: string(linkPayload), updated: instant},
	})
	slices.SortFunc(result, func(a, b reviewTagAuthority) int { return strings.Compare(a.tag.ID, b.tag.ID) })
	return result, nil
}

type reviewTagAuthority struct {
	tag                     Tag
	membershipRevision      int64
	tagCurrent, linkCurrent syncBackfillCurrent
	tagPresent, linkPresent bool
}

// Snapshot actual membership and Tag authority independently of derived search
// text. Missing current projections remain missing; this read never repairs them.
func readReviewTagAuthority(ctx context.Context, tx *sql.Tx, itemID string) ([]reviewTagAuthority, error) {
	ids, err := queryIDs(ctx, tx, `SELECT CASE WHEN length(CAST(tag_id AS BLOB))<=512 THEN tag_id END
 FROM item_tags WHERE item_id=? ORDER BY tag_id`, itemID)
	if err != nil {
		return nil, err
	}
	result := make([]reviewTagAuthority, 0, len(ids))
	for _, id := range ids {
		tag, err := loadTag(ctx, tx, id)
		if errors.Is(err, ErrNotFound) {
			return nil, ErrDomainState
		}
		if err != nil {
			return nil, err
		}
		identity := projectionPair(itemID, id)
		value := reviewTagAuthority{tag: tag}
		err = tx.QueryRowContext(ctx, "SELECT revision FROM projection_revisions WHERE entity_type='item_tag' AND entity_id=?", identity).
			Scan(&value.membershipRevision)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrDomainState
		}
		if err != nil {
			return nil, err
		}
		if value.membershipRevision < 1 || value.membershipRevision > maxSafeInteger {
			return nil, ErrDomainState
		}
		for _, target := range []struct {
			kind, identity string
			revision       int64
			current        *syncBackfillCurrent
			present        *bool
		}{
			{"tag", id, tag.Revision, &value.tagCurrent, &value.tagPresent},
			{"item_tag", identity, value.membershipRevision, &value.linkCurrent, &value.linkPresent},
		} {
			*target.current, *target.present, err = readSyncBackfillCurrent(ctx, tx, target.kind, target.identity)
			if err != nil {
				return nil, err
			}
			if *target.present {
				if target.current.revision != target.revision {
					return nil, ErrDomainState
				}
				if err = validateCurrentProjectionSource(ctx, tx, target.kind, target.identity, target.revision, []byte(target.current.payload)); err != nil {
					return nil, err
				}
			}
		}
		result = append(result, value)
	}
	return result, nil
}
