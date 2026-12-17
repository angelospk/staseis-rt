package history

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"unicode/utf8"

	"github.com/angelospk/athens-transit-rt/internal/gtfs"
)

// A writer publishes complete journals by rename. Only the single Athens
// server may enroll observations; offline readers can safely race a rename.
const maxJournalBytes = 4 << 20

type observationJournal struct {
	seen         map[string]observation
	prefix       []byte // original complete records, plus any complete last object
	needsNewline bool
	partial      bool
}

func readObservationJournal(path, modified string) (observationJournal, error) {
	j := observationJournal{seen: map[string]observation{}}
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return j, nil
	}
	if err != nil {
		return j, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxJournalBytes+1))
	if len(raw) > maxJournalBytes {
		err = fmt.Errorf("journal exceeds %d bytes", maxJournalBytes)
	}
	incompleteRead := err != nil
	pos := 0
	for n := 1; pos < len(raw); n++ {
		line, _, terminated := bytes.Cut(raw[pos:], []byte{'\n'})
		if !terminated && incompleteRead {
			break
		} // not necessarily the actual last line
		var o observation
		if e := decodeObservation(line, &o); e != nil {
			if !terminated && partialObservation(line) {
				j.partial = true
				break
			}
			if err == nil {
				err = fmt.Errorf("line %d: %w", n, e)
			}
		} else {
			// Regenerate the exact key, including escaping, using the public encoder.
			stamp := (&gtfs.Feed{Meta: gtfs.Meta{LastModified: modified, StopSuspensions: o.Closed}}).Version()
			if len(stamp) > 256 {
				if err == nil {
					err = fmt.Errorf("line %d: invalid public stamp length", n)
				}
			} else {
				if prev, ok := j.seen[stamp]; ok && prev.ID != o.ID {
					o.ID = "" // sticky: existing CSV rows cannot disambiguate a reused stamp
				}
				j.seen[stamp] = o
			}
		}
		pos += len(line)
		if !terminated {
			// JSON complete without LF: keep the complete observation, even if it is
			// the second half of a collision. A sole writer can restore framing.
			j.needsNewline = true
			break
		}
		pos++
	}
	j.prefix = raw[:pos]
	return j, err
}

func decodeObservation(line []byte, o *observation) error {
	if err := json.Unmarshal(line, o); err != nil {
		return err
	}
	if len(o.ID) != 64 || !hexPrefix(o.ID) {
		return fmt.Errorf("invalid observation identity")
	}
	// A v1 record is exactly one encoder-produced object, with no duplicate,
	// missing or unknown fields. In particular json.Unmarshal alone accepts
	// nulls for bools and duplicate keys, which are not evidence.
	canon, err := json.Marshal(o)
	if err != nil {
		return err
	}
	if !bytes.Equal(canon, line) {
		return fmt.Errorf("noncanonical observation")
	}
	return nil
}

func hexPrefix(s string) bool {
	for i := range len(s) {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// Only a strict prefix of the v1 JSON encoder's schema can be discarded,
// and only at a physical EOF without LF. No generic "bad last line" repair.
func partialObservation(b []byte) bool {
	// Go only writes valid UTF-8. A single cut at EOF can split its last rune.
	for tail := b; len(tail) > 0 && utf8.FullRune(tail); {
		if r, n := utf8.DecodeRune(tail); r == utf8.RuneError && n == 1 {
			return false
		} else {
			tail = tail[n:]
		}
	}
	s := string(b)
	const start = `{"ID":"`
	if len(s) < len(start) {
		return len(s) > 0 && bytes.HasPrefix([]byte(start), b)
	}
	if s[:len(start)] != start {
		return false
	}
	s = s[len(start):]
	n := min(len(s), 64)
	if !hexPrefix(s[:n]) {
		return false
	}
	if len(s) <= 64 {
		return true
	}
	s = s[64:]
	const closed = `","Closed":`
	if len(s) < len(closed) {
		return closed[:len(s)] == s
	}
	if s[:len(closed)] != closed {
		return false
	}
	s = s[len(closed):]
	if len(s) <= 4 && "null"[:len(s)] == s {
		return true
	} // root close is still pending
	if len(s) == 0 || s[0] != '{' {
		return false
	}
	s = s[1:]
	var prev string
	havePrev := false
	if s == "}" {
		return true
	} // finished empty map, missing root close
	for len(s) > 0 {
		if s[0] != '"' {
			return false
		}
		dec := json.NewDecoder(bytes.NewBufferString(s))
		var key string
		if err := dec.Decode(&key); err != nil {
			return err == io.ErrUnexpectedEOF
		}
		canon, _ := json.Marshal(key)
		n := int(dec.InputOffset())
		if string(canon) != s[:n] || (havePrev && key <= prev) {
			return false
		}
		prev, havePrev = key, true
		s = s[n:]
		if len(s) == 0 {
			return true
		}
		if s[0] != ':' {
			return false
		}
		s = s[1:]
		if len(s) == 0 {
			return true
		}
		val := "false"
		if s[0] == 't' {
			val = "true"
		}
		if len(s) <= len(val) {
			return val[:len(s)] == s
		}
		if s[:len(val)] != val {
			return false
		}
		s = s[len(val):]
		if s == "}" {
			return true
		} // finished map, missing root close
		if s[0] != ',' {
			return false
		}
		s = s[1:]
	}
	return true
}

func (j observationJournal) write(path string, add *observation) error {
	b := bytes.NewBuffer(j.prefix) // reused only after all matching decisions
	if j.needsNewline {
		b.WriteByte('\n')
	}
	if add != nil {
		if err := json.NewEncoder(b).Encode(add); err != nil {
			return err
		}
	}
	if b.Len() > maxJournalBytes {
		return fmt.Errorf("journal would exceed %d bytes", maxJournalBytes)
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".observations-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	// Keep the historical archive-reader permissions for entries from v1.
	err = tmp.Chmod(0o644)
	if err == nil {
		_, err = tmp.Write(b.Bytes())
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
