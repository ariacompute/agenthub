package audit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// The chain is hash = sha256(prev_hash || canonical(event)). Canonical means a
// fixed field order, separator and number formatting, so the digest can be
// recomputed from a row read back out of PostgreSQL months later, by a different
// binary, on a different platform.
//
// The hash of the row itself is excluded from its own input (an obviously
// circular definition) and prev_hash is supplied explicitly.
const fieldSeparator = "\x1f"

// Canonical serialises the hashable part of an event.
func Canonical(e Event) []byte {
	var b strings.Builder
	write := func(s string) {
		b.WriteString(s)
		b.WriteString(fieldSeparator)
	}
	write(e.EventID)
	write(e.Time.UTC().Format(time.RFC3339Nano))
	write(e.RequestID)
	write(e.Source)
	write(e.ActorKind)
	write(e.ActorID)
	write(e.ActorLabel)
	write(e.OwnerID)
	write(e.IP)
	write(e.Method)
	write(e.Path)
	write(e.Action)
	write(e.ResourceID)
	write(e.ResourceKind)
	write(strconv.Itoa(e.Status))
	write(e.ErrorCode)
	write(strconv.FormatBool(e.ReadOnly))
	write(strconv.Itoa(e.LatencyMS))
	write(e.UserAgent)
	write(canonicalMetadata(e))
	// The task id is appended only when there is one. Rows written before the
	// column existed carry "": writing the separator unconditionally would give
	// every historical row a digest that no longer recomputes, and the verifier
	// would accuse months of healthy history of tampering. A row that does
	// carry an id commits to it, so editing the column breaks its link.
	if e.TaskID != "" {
		write(e.TaskID)
	}
	return []byte(b.String())
}

// canonicalMetadata renders the metadata part of the digest: the map when the
// event carries one, otherwise the stored document verbatim.
//
// The map is marshalled, which encoding/json does with sorted keys by contract,
// so the same map always hashes the same way. A document that was never a map —
// an array left by an older build or by a hand written row — cannot be rebuilt
// that way, so it is canonicalised by decoding it and encoding it again: jsonb
// normalises spacing and key order differently from encoding/json, and hashing
// its raw text would accuse a healthy row of tampering.
func canonicalMetadata(e Event) string {
	if len(e.Metadata) > 0 {
		raw, err := json.Marshal(e.Metadata)
		if err != nil {
			return ""
		}
		return string(raw)
	}
	return canonicalDocument(e.MetadataRaw)
}

// canonicalDocument re-encodes a document the way this package would have
// marshalled it. An unreadable document contributes nothing, which is the same
// blind spot an unencodable map has: the row is still written, and its hash is
// whatever the writer computed for it.
func canonicalDocument(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return ""
	}
	// A value decoded from JSON always re-encodes; the error branch would only
	// be reachable by breaking that invariant, which encoding/json forbids.
	out, _ := json.Marshal(v)
	if string(out) == "null" {
		// The column treats JSON null as "absent" (model.NewJSONField), so the
		// digest has to agree with the column.
		return ""
	}
	return string(out)
}

// Hash returns the chain link for e given the previous link.
func Hash(prev string, e Event) string {
	h := sha256.New()
	h.Write([]byte(prev))
	h.Write([]byte(fieldSeparator))
	h.Write(Canonical(e))
	return hex.EncodeToString(h.Sum(nil))
}

// Stamp assigns prev_hash and hash to events in order, starting from prev, and
// returns the new tail. An empty batch returns prev unchanged.
//
// Times are truncated to microseconds first: that is the precision PostgreSQL
// keeps, and Verify recomputes the hash from the row read back, so hashing a
// nanosecond value would report the very first row as tampered.
//
// This is the only implementation of the link rule. The PostgreSQL store calls
// it inside the transaction that holds the chain lock; an in-memory store calls
// it directly. Both therefore produce the same chain, and the rule cannot drift
// between them.
func Stamp(prev string, events []Event) string {
	for i := range events {
		events[i].Time = events[i].Time.UTC().Truncate(time.Microsecond)
		events[i].PrevHash = prev
		events[i].Hash = Hash(prev, events[i])
		prev = events[i].Hash
	}
	return prev
}

// Verification is the answer of a chain check.
type Verification struct {
	Checked int64 `json:"checked"`
	OK      bool  `json:"ok"`
	// BrokenAt is the event id of the first row whose hash does not match, or
	// whose prev_hash does not match its predecessor.
	BrokenAt string `json:"brokenAt,omitempty"`
	BrokenID int64  `json:"brokenId,omitempty"`
	Reason   string `json:"reason,omitempty"`
	// Anchored says the walk did not begin at the start of history: the trail
	// was pruned, or a time window was supplied. AnchorAt is the first row
	// checked and AnchorSource is where its seed came from.
	Anchored     bool   `json:"anchored,omitempty"`
	AnchorAt     string `json:"anchorAt,omitempty"`
	AnchorSource string `json:"anchorSource,omitempty"`
}

const (
	// AnchorRetention is a seed recorded by the retention job when it removed
	// the predecessor of the current chain head. It is trusted: the head must
	// point at exactly this hash.
	AnchorRetention = "retention"
	// AnchorInferred takes the seed from the first row's own prev_hash. It is
	// the fallback for trails pruned before anchors were recorded, for a manual
	// expiry, and for windows that do not start at the head of the table.
	AnchorInferred = "inferred"
)

// VerifySegment checks rows that arrive in ascending id order. seed is the hash
// of the row before the first one: empty for a genesis row, the retained anchor
// for a pruned trail, or rows[0].PrevHash for a walk that starts mid-chain.
// The first row is still hash-checked against that seed, so trusting a head's
// own prev_hash cannot hide a rewritten row.
//
// A segment check is what makes this affordable: verifying a year of audit
// history does not need the whole table in memory, and a broken link is found at
// the same place either way.
func VerifySegment(seed string, rows []Event) (string, *Verification) {
	prev := seed
	var checked int64
	for i := range rows {
		row := rows[i]
		checked++
		want := Hash(prev, row)
		if row.PrevHash != prev {
			return prev, &Verification{
				Checked:  checked,
				BrokenAt: row.EventID,
				BrokenID: 0,
				Reason:   "prev_hash does not match the previous row",
			}
		}
		if row.Hash != want {
			return prev, &Verification{
				Checked:  checked,
				BrokenAt: row.EventID,
				Reason:   "hash does not match the recorded content",
			}
		}
		prev = row.Hash
	}
	return prev, nil
}
