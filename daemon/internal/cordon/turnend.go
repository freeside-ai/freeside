package cordon

type turnEnds struct {
	ended func()

	depth           int
	inString        bool
	escaped         bool
	member          memberPhase
	capture         bool
	captured        []byte
	overflow        bool
	typeKey, result bool
	stringIsKey     bool
}

type memberPhase int

const (
	memberNone memberPhase = iota
	memberKey
	memberColon
	memberValue
	memberAfterValue
)

const maxCaptured = len("result")

func newTurnEnds(ended func()) *turnEnds {
	return &turnEnds{ended: ended, captured: make([]byte, 0, maxCaptured)}
}

func (t *turnEnds) Write(p []byte) (int, error) {
	for _, c := range p {
		t.next(c)
	}
	return len(p), nil
}

func (t *turnEnds) next(c byte) {
	if c == '\n' {
		if t.result {
			t.ended()
		}
		*t = turnEnds{ended: t.ended, captured: t.captured[:0]}
		return
	}
	if t.inString {
		t.stringByte(c)
		return
	}
	switch c {
	case '"':
		t.inString = true
		top := t.depth == 1
		t.stringIsKey = top && t.member == memberKey
		t.capture = t.stringIsKey || (top && t.member == memberValue && t.typeKey)
		t.captured, t.overflow = t.captured[:0], false
		if top && t.member == memberValue {
			t.member = memberAfterValue
		}
	case '{', '[':
		if t.depth == 1 && t.member == memberValue {
			t.member = memberAfterValue
		}
		t.depth++
		if t.depth == 1 && c == '{' {
			t.member = memberKey
		}
	case '}', ']':
		t.depth--
	case ':':
		if t.depth == 1 && t.member == memberColon {
			t.member = memberValue
		}
	case ',':
		if t.depth == 1 {
			t.member, t.typeKey = memberKey, false
		}
	case ' ', '\t', '\r':
	default:
		if t.depth == 1 && t.member == memberValue {
			t.member = memberAfterValue
		}
	}
}

func (t *turnEnds) stringByte(c byte) {
	switch {
	case t.escaped:
		t.escaped = false
	case c == '\\':
		t.escaped, t.overflow = true, true
	case c == '"':
		t.inString = false
		if t.capture {
			word := string(t.captured)
			if t.stringIsKey {
				t.typeKey = !t.overflow && word == "type"
				t.member = memberColon
			} else if !t.overflow && word == "result" {
				t.result = true
			}
		} else if t.stringIsKey {
			t.member = memberColon
		}
		t.capture = false
	case t.capture:
		if len(t.captured) < maxCaptured {
			t.captured = append(t.captured, c)
		} else {
			t.overflow = true
		}
	}
}
