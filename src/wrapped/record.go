package wrapped

import (
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Part is a group of values that Hypixel shows or hides together, or that comes from its own response. Each part has
// its own time, because a player can turn an API category on months after they were first seen. A part that is missing
// was never visible, which is not the same as 0: comparing against 0 would show a whole account as one month's gain.
// Inside a part, a key that is missing is 0.
type Part uint8

const (
	// PartProgress: SkyBlock XP, slayers, dungeons, Kuudra, kills, deaths, pests.
	PartProgress Part = 1
	// PartActivity: everything else that isn't on a leaderboard (secrets, powder, contests, auctions, ...).
	PartActivity    Part = 2
	PartSkills      Part = 3
	PartCollections Part = 4
	// PartNetworth: all of it, museum included, so only for profiles whose museum is known (see src/store/wrapped.go).
	PartNetworth Part = 5
	// PartMuseum: museum XP.
	PartMuseum Part = 6
)

// Section is one part as of a time.
type Section struct {
	At     time.Time
	Values map[string]int64
}

// Record is what is known about one player on one profile at one time.
type Record map[Part]Section

// Set adds a part. Values of 0 or less are left out.
func (r Record) Set(part Part, at time.Time, values map[string]int64) {
	kept := make(map[string]int64, len(values))
	for key, value := range values {
		if value > 0 {
			kept[key] = value
		}
	}
	r[part] = Section{At: at.Truncate(time.Second), Values: kept}
}

// A stored record is a format byte, a byte saying whether the rest is zstd, then per part: its id, uvarint unix
// seconds, uvarint count, the uvarint differences between the sorted key ids, the uvarint values, and last a uvarint
// count of values without an id, each a uvarint length, the name and the uvarint value. It needs nothing else to be
// read: no dictionary and no other table, so a copy of the table is complete on its own.
const (
	recordFormat     byte = 1
	recordPlain      byte = 0
	recordCompressed byte = 1

	maxRecordSize = 1 << 20
)

var (
	recordEncoder, _ = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBetterCompression),
		zstd.WithEncoderConcurrency(2), zstd.WithLowerEncoderMem(true), zstd.WithEncoderCRC(true))
	recordDecoder, _ = zstd.NewReader(nil, zstd.WithDecoderConcurrency(2), zstd.WithDecoderMaxMemory(maxRecordSize))

	errBadRecord = errors.New("wrapped: bad record")
)

func encode(r Record) []byte {
	body := make([]byte, 0, 512)
	for _, part := range slices.Sorted(maps.Keys(r)) {
		section := r[part]
		var known, named []string
		for key := range section.Values {
			if Known(key) {
				known = append(known, key)
			} else {
				named = append(named, key)
			}
		}
		slices.SortFunc(known, func(a, b string) int { return keyIDs[a] - keyIDs[b] })
		slices.Sort(named)

		body = append(body, byte(part))
		body = binary.AppendUvarint(body, uint64(max(0, section.At.Unix())))
		body = binary.AppendUvarint(body, uint64(len(known)))
		previous := 0
		for _, key := range known {
			body = binary.AppendUvarint(body, uint64(keyIDs[key]-previous))
			previous = keyIDs[key]
		}
		for _, key := range known {
			body = binary.AppendUvarint(body, uint64(section.Values[key]))
		}
		body = binary.AppendUvarint(body, uint64(len(named)))
		for _, key := range named {
			body = binary.AppendUvarint(body, uint64(len(key)))
			body = append(body, key...)
			body = binary.AppendUvarint(body, uint64(section.Values[key]))
		}
	}

	if compressed := recordEncoder.EncodeAll(body, nil); len(compressed) < len(body) {
		return append([]byte{recordFormat, recordCompressed}, compressed...)
	}
	return append([]byte{recordFormat, recordPlain}, body...)
}

func decode(data []byte) (Record, error) {
	if len(data) < 2 {
		return nil, errBadRecord
	}
	if data[0] != recordFormat {
		return nil, fmt.Errorf("wrapped: record format %d is newer than this build", data[0])
	}
	body := data[2:]
	if data[1] == recordCompressed {
		var err error
		if body, err = recordDecoder.DecodeAll(body, nil); err != nil {
			return nil, fmt.Errorf("%w: %v", errBadRecord, err)
		}
	}

	bad := false
	next := func() uint64 {
		value, n := binary.Uvarint(body)
		if n <= 0 {
			bad, body = true, nil
			return 0
		}
		body = body[n:]
		return value
	}

	out := Record{}
	for len(body) > 0 {
		part := Part(body[0])
		body = body[1:]
		section := Section{At: time.Unix(int64(next()), 0).UTC(), Values: map[string]int64{}}

		count := next()
		if bad || count > uint64(len(keys)) {
			return nil, errBadRecord
		}
		names := make([]string, count)
		id := uint64(0)
		for i := range names {
			id += next()
			if bad || id == 0 || id > uint64(len(keys)) {
				return nil, errBadRecord
			}
			names[i] = keys[id-1]
		}
		for _, name := range names {
			section.Values[name] = int64(next())
		}
		for range next() {
			size := next()
			if bad || size > uint64(len(body)) {
				return nil, errBadRecord
			}
			name := string(body[:size])
			body = body[size:]
			section.Values[name] = int64(next())
		}
		if bad {
			return nil, errBadRecord
		}
		out[part] = section
	}
	return out, nil
}
