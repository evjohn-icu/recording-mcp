// Package diarization holds the pure Community-1 speaker attribution shared
// by the runtime projection (memory.RefreshSpeakerTurnMapTx) and the one-shot
// v27 schema migration backfill. It must stay free of database types so both
// call sites run exactly the same conservative rules.
package diarization

import (
	"encoding/json"
	"sort"
	"strings"
)

// LabelPrefix marks a speaker label that comes from a diarization run. The
// prefix is part of the binding contract: identity proposals for these labels
// are always re-reviewed per run, because the run id inside the label makes a
// rerun (new generation → new run id) a different label.
const LabelPrefix = "diar:"

// Label builds the run-scoped anonymous speaker label of one diarization
// speaker inside one run.
func Label(runID, speaker string) string {
	return LabelPrefix + runID + ":" + speaker
}

// IsLabel reports whether label carries the diarization prefix.
func IsLabel(label string) bool {
	return strings.HasPrefix(label, LabelPrefix)
}

// CoverageFraction is the minimum share of a turn's duration the single
// candidate speaker must cover. Below it the turn stays unknown: a
// one-millisecond sliver is not evidence of who spoke.
const CoverageFraction = 0.5

// Segment is one diarization speaker segment in the recording clock.
// Ambiguous marks a segment whose source_kind is "ambiguous" (Community-1
// overlap): it can never support an attribution.
type Segment struct {
	StartMS   int64
	EndMS     int64
	Speaker   string
	Ambiguous bool
}

// Turn is one turn as the attribution needs it.
type Turn struct {
	ID              string
	GlobalStartMS   *int64
	GlobalEndMS     *int64
	SpeakerScopedID *string
}

// ParseSegmentPayload decodes one speaker_segment event payload. ok is false
// when the payload is malformed or names no speaker; the projection skips such
// events instead of misattributing them.
func ParseSegmentPayload(payload []byte) (speaker string, ambiguous bool, ok bool) {
	var decoded struct {
		Speaker    string `json:"speaker"`
		SourceKind string `json:"source_kind"`
	}
	if err := json.Unmarshal(payload, &decoded); err != nil || decoded.Speaker == "" {
		return "", false, false
	}
	return decoded.Speaker, decoded.SourceKind == "ambiguous", true
}

// AssignSpeakers resolves the diarization speaker of each turn,
// conservatively. A turn is attributed only when
//   - it has a usable global interval and carries no ASR speaker label (the
//     transcript's own claim always wins);
//   - no ambiguous segment intersects it;
//   - exactly one distinct diarization label intersects it;
//   - the union of that label's intersecting segments covers at least half of
//     the turn duration.
//
// Everything else — cross-speaker turns, overlaps of different speakers,
// sparse coverage, unknown times — stays unmapped (unknown). Turns are never
// split; splitting requires a new transcript revision, not a projection.
//
// The segments are sorted by start time once and augmented with a prefix
// maximum of their end times. Each turn then costs two binary searches — the
// first segment that can reach into the turn, and the first segment that
// starts at or after the turn's end — plus a scan of exactly the overlapping
// candidates, with no per-turn allocation: the union merges the candidates
// streamingly because clipping to the turn preserves the start order, and the
// single-speaker scan returns as soon as a second label or an ambiguous
// segment appears.
func AssignSpeakers(turns []Turn, segments []Segment) map[string]string {
	sorted := append([]Segment(nil), segments...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].StartMS < sorted[j].StartMS })
	// prefixMaxEnd[i] is the largest end time among sorted[:i+1]; it bounds the
	// prefix of segments that have already ended and lets the candidate search
	// skip long-disjoint history instead of rescanning it per turn.
	prefixMaxEnd := make([]int64, len(sorted))
	var reach int64
	for i, seg := range sorted {
		if seg.EndMS > reach {
			reach = seg.EndMS
		}
		prefixMaxEnd[i] = reach
	}
	out := map[string]string{}
	for _, turn := range turns {
		if turn.GlobalStartMS == nil || turn.GlobalEndMS == nil || turn.SpeakerScopedID != nil {
			continue
		}
		start, end := *turn.GlobalStartMS, *turn.GlobalEndMS
		if end <= start {
			continue
		}
		speaker, covered := speakerForInterval(sorted, prefixMaxEnd, start, end)
		if speaker == "" {
			continue
		}
		if float64(covered)/float64(end-start) < CoverageFraction {
			continue
		}
		out[turn.ID] = speaker
	}
	return out
}

// speakerForInterval returns the single speaker whose segments intersect
// [start,end) plus the union duration of the clipped intersections, or ""
// when the interval is ambiguous. sorted must be ordered by StartMS and
// prefixMaxEnd must carry the running maximum end time of sorted.
func speakerForInterval(sorted []Segment, prefixMaxEnd []int64, start, end int64) (string, int64) {
	// The first candidate is the first segment whose end reaches into the
	// interval; everything before it ends at or before `start`.
	first := sort.Search(len(sorted), func(i int) bool { return prefixMaxEnd[i] > start })
	// Segments are ordered by start time: everything at or after `end` is
	// disjoint from the interval, so the scan stops there.
	limit := sort.Search(len(sorted), func(i int) bool { return sorted[i].StartMS >= end })
	speaker := ""
	union := int64(0)
	far := start
	for i := first; i < limit; i++ {
		seg := sorted[i]
		if seg.EndMS <= start {
			continue // a long earlier segment can shadow a short later one
		}
		if seg.Ambiguous {
			return "", 0
		}
		overlapStart, overlapEnd := max(seg.StartMS, start), min(seg.EndMS, end)
		if speaker == "" {
			speaker = seg.Speaker
		} else if seg.Speaker != speaker {
			return "", 0 // a second label crosses the turn: unknown
		}
		// sorted order keeps overlapStart non-decreasing, so the clipped
		// intersections arrive already ordered and merge in place.
		if overlapEnd > far {
			if overlapStart > far {
				union += overlapEnd - overlapStart
			} else {
				union += overlapEnd - far
			}
			far = overlapEnd
		}
	}
	return speaker, union
}
