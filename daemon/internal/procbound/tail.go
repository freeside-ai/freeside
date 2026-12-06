package procbound

type TailBuffer struct {
	buf       []byte
	start     int
	max       int
	truncated bool
}

func NewTailBuffer(limit int64) *TailBuffer {
	return &TailBuffer{max: int(max(limit, 0))}
}

func (b *TailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if n == 0 {
		return 0, nil
	}
	if n >= b.max {
		b.truncated = b.truncated || n > b.max || len(b.buf) > 0
		if b.max == 0 {
			return n, nil
		}
		if cap(b.buf) < b.max {
			b.buf = make([]byte, b.max)
		}
		b.buf = b.buf[:b.max]
		copy(b.buf, p[n-b.max:])
		b.start = 0
		return n, nil
	}
	if room := b.max - len(b.buf); room > 0 {
		keep := min(room, len(p))
		b.grow(keep)
		b.buf = append(b.buf, p[:keep]...)
		p = p[keep:]
	}
	if len(p) > 0 {
		b.truncated = true
	}
	for len(p) > 0 {
		c := copy(b.buf[b.start:], p)
		p = p[c:]
		b.start = (b.start + c) % b.max
	}
	return n, nil
}

func (b *TailBuffer) grow(n int) {
	if len(b.buf)+n <= cap(b.buf) {
		return
	}
	next := min(max(2*cap(b.buf), len(b.buf)+n), b.max)
	grown := make([]byte, len(b.buf), next)
	copy(grown, b.buf)
	b.buf = grown
}

func (b *TailBuffer) Bytes() []byte {
	return append(append([]byte(nil), b.buf[b.start:]...), b.buf[:b.start]...)
}

func (b *TailBuffer) Truncated() bool {
	return b.truncated
}
