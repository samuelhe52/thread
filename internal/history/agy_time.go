package history

import (
	"encoding/binary"
	"path/filepath"
	"time"
)

// Step types in Antigravity's conversation database.
const (
	agyPlannerStep = 15
	agyErrorStep   = 17
)

type agyStep struct {
	index, kind int
	created     time.Time
}

// agyEndTimes reads when each turn's last step completed. Transcripts only
// record when a step was created, often many seconds before the reply finished.
func agyEndTimes(th *Thread) {
	want := make(map[int]*Turn)
	for _, t := range th.Turns {
		if t.agyEnd.kind != 0 && !t.agyEnd.created.IsZero() {
			want[t.agyEnd.index] = t
		}
	}
	if len(want) == 0 {
		return
	}
	db := openDB(filepath.Join(Home("agy"), "conversations", th.ID+".db"))
	if db == nil {
		return
	}
	defer db.Close()
	queryRows(db, "SELECT idx, step_type, metadata FROM steps WHERE step_type IN (?, ?)", func(r map[string]any) {
		t := want[number(r["idx"])]
		metadata, _ := r["metadata"].([]byte)
		if t == nil || number(r["step_type"]) != t.agyEnd.kind {
			return
		}
		// An index can be reused by a different step. Transcripts truncate
		// created_at to a second, so the same step agrees to that precision.
		created, completed := agyStepTimes(metadata)
		if !completed.IsZero() && created.Unix() == t.agyEnd.created.Unix() {
			t.End = completed
		}
	}, agyPlannerStep, agyErrorStep)
}

// agyStepTimes reads created_at (field 1) and completed_at (field 8) from a
// serialized CortexStepMetadata.
func agyStepTimes(metadata []byte) (created, completed time.Time) {
	ok := protoFields(metadata, func(field, _ uint64, body []byte) {
		if body == nil || field != 1 && field != 8 {
			return
		}
		var seconds, nanos uint64
		if !protoFields(body, func(field, value uint64, _ []byte) {
			switch field {
			case 1:
				seconds = value
			case 2:
				nanos = value
			}
		}) || seconds == 0 {
			return
		}
		at := time.Unix(int64(seconds), int64(nanos))
		if field == 1 {
			created = at
		} else {
			completed = at
		}
	})
	if !ok {
		return time.Time{}, time.Time{}
	}
	return created, completed
}

// protoFields visits top-level protobuf fields and reports whether b was well
// formed. body is set for length-delimited fields, value for varints.
func protoFields(b []byte, visit func(field, value uint64, body []byte)) bool {
	for len(b) > 0 {
		key, n := binary.Uvarint(b)
		if n <= 0 {
			return false
		}
		b = b[n:]
		var skip int
		switch key & 7 {
		case 0:
			value, n := binary.Uvarint(b)
			if n <= 0 {
				return false
			}
			visit(key>>3, value, nil)
			skip = n
		case 1:
			skip = 8
		case 2:
			size, n := binary.Uvarint(b)
			if n <= 0 || size > uint64(len(b)-n) {
				return false
			}
			skip = n + int(size)
			visit(key>>3, 0, b[n:skip])
		case 5:
			skip = 4
		default:
			return false
		}
		if skip > len(b) {
			return false
		}
		b = b[skip:]
	}
	return true
}
