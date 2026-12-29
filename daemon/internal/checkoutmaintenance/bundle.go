package checkoutmaintenance

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/pathfold"
)

func (r *repository) bundlePack(b *domain.MaintenanceBundle, target string, data []byte) ([]byte, error) {
	if !b.Matches(data) {
		return nil, denied
	}
	header, pack, ok := bytes.Cut(data, []byte("\n\n"))
	if !ok || len(header) > 1<<20 || bytes.ContainsAny(header, "\r\x00") {
		return nil, denied
	}
	lines := strings.Split(string(header), "\n")
	if len(lines) != len(b.Prerequisites)+2 || lines[0] != "# v2 git bundle" {
		return nil, denied
	}
	tip, ref, ok := strings.Cut(lines[len(lines)-1], " ")
	if !ok || tip != target || !strings.HasPrefix(ref, "refs/heads/") || strings.ContainsAny(ref, " \r\t\x00") {
		return nil, denied
	}
	if _, err := r.run(nil, "check-ref-format", ref); err != nil {
		return nil, err
	}
	var ids []string
	for _, line := range lines[1 : len(lines)-1] {
		id, _, _ := strings.Cut(line, " ")
		if !strings.HasPrefix(id, "-") {
			return nil, denied
		}
		ids = append(ids, id[1:])
	}
	slices.Sort(ids)
	if !slices.Equal(ids, b.Prerequisites) {
		return nil, denied
	}
	return pack, nil
}

func packBudget(pack []byte) (int, error) {
	if len(pack) < 32 || string(pack[:4]) != "PACK" || binary.BigEndian.Uint32(pack[4:]) != 2 {
		return 0, denied
	}
	count := int(binary.BigEndian.Uint32(pack[8:]))
	if count < 1 || count > maxObjects {
		return 0, denied
	}
	input := bytes.NewReader(pack[12 : len(pack)-20])
	var inflated, expanded int64
	for range count {
		c, err := input.ReadByte()
		if err != nil {
			return 0, err
		}
		kind := c >> 4 & 7
		size := int64(c & 15)
		for shift := 4; c&128 != 0; shift += 7 {
			c, err = input.ReadByte()
			if err != nil || shift > 25 {
				return 0, denied
			}
			size |= int64(c&127) << shift
		}
		inflated += size
		if inflated > maxBytes {
			return 0, denied
		}
		switch kind {
		case 1, 2, 3, 4:
		case 6:
			for i := 0; ; i++ {
				v, err := input.ReadByte()
				if err != nil || i > 9 {
					return 0, denied
				}
				if v&128 == 0 {
					break
				}
			}
		case 7:
			if _, err = io.CopyN(io.Discard, input, 20); err != nil {
				return 0, err
			}
		default:
			return 0, denied
		}
		z, err := zlib.NewReader(input)
		if err != nil {
			return 0, err
		}
		var prefix bytes.Buffer
		_, err = io.CopyN(&prefix, z, min(size, 20))
		n, restErr := io.Copy(io.Discard, io.LimitReader(z, size+1))
		if closeErr := z.Close(); err != nil || restErr != nil || closeErr != nil || n+int64(prefix.Len()) != size {
			return 0, denied
		}
		if kind >= 6 {
			source, err := binary.ReadUvarint(&prefix)
			result, resultErr := binary.ReadUvarint(&prefix)
			if err != nil || resultErr != nil || source > maxBytes || result > maxBytes {
				return 0, denied
			}
			size = int64(result)
		}
		expanded += size
		if expanded > maxBytes {
			return 0, denied
		}
	}
	if input.Len() != 0 {
		return 0, denied
	}
	return count, nil
}

func (r *repository) reachable(ids ...string) (map[string]bool, error) {
	out, err := r.run(nil, append([]string{"rev-list", "--objects", "--no-object-names"}, ids...)...)
	if err != nil {
		return nil, err
	}
	found := map[string]bool{}
	for id := range strings.SplitSeq(strings.TrimSuffix(out, "\n"), "\n") {
		if !pathfold.ValidSHA1Hex(id) || len(found) >= maxObjects {
			return nil, denied
		}
		found[id] = true
	}
	return found, nil
}

func (r *repository) prove(m *domain.MaintenanceComparison) error {
	b := m.Base
	if err := r.require(b.Target, b.Old, m.MergeCommit); err != nil {
		return err
	}
	for _, ancestor := range []string{b.Old, m.MergeCommit} {
		if _, err := r.run(nil, "merge-base", "--is-ancestor", ancestor, b.Target); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) fastForward(m *domain.MaintenanceComparison, data []byte) error {
	b := m.Base
	if b.Bundle == nil {
		return s.local.prove(m)
	}
	pack, err := s.local.bundlePack(b.Bundle, b.Target, data)
	if err != nil {
		return err
	}
	count, err := packBudget(pack)
	if err != nil {
		return err
	}
	ids := b.Bundle.Prerequisites
	if err = s.local.require(ids...); err != nil {
		return err
	}
	prereqs, err := s.local.reachable(ids...)
	if err != nil {
		return err
	}
	q, err := newRepository(s.ctx)
	if err != nil {
		return err
	}
	defer q.close()
	for id := range prereqs {
		raw, err := s.local.root.ReadFile(objectPath(id))
		if err != nil {
			return err
		}
		if err = q.put(id, raw); err != nil {
			return err
		}
	}
	if _, err = q.run(bytes.NewReader(pack), "unpack-objects", "--strict", "-q"); err != nil {
		return err
	}
	if err = q.verify(); err != nil {
		return err
	}
	if err = q.prove(m); err != nil {
		return err
	}
	needed, err := q.reachable(b.Target)
	if err != nil {
		return err
	}
	var added []string
	received := 0
	err = fs.WalkDir(q.root.FS(), "objects", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		id := strings.Replace(strings.TrimPrefix(path, "objects/"), "/", "", 1)
		if !pathfold.ValidSHA1Hex(id) || path != objectPath(id) {
			return denied
		}
		if !prereqs[id] {
			received++
			if !needed[id] {
				return denied
			}
			if ok, err := s.exists(s.common + "/" + path); err != nil || ok {
				return err
			}
			raw, err := q.root.ReadFile(path)
			if err != nil {
				return err
			}
			if err = s.local.put(id, raw); err != nil {
				return err
			}
			added = append(added, id)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err = s.local.verify(); err != nil {
		return err
	}
	if err = s.local.prove(m); err != nil {
		return err
	}
	if received != count {
		return denied
	}
	if err = s.idle(m.BaseRef); err != nil {
		return err
	}
	current, err := s.ref(m.BaseRef)
	if err != nil || current.OID != b.Old && current.OID != b.Target {
		return denied
	}
	for _, id := range added {
		if err = s.importObject(id); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) importObject(id string) error {
	dst := s.common + "/" + objectPath(id)
	raw, err := s.local.root.ReadFile(objectPath(id))
	if err != nil {
		return err
	}
	if err = s.check(); err != nil {
		return err
	}
	if err = s.root.MkdirAll(s.common+"/objects/"+id[:2], 0o700); err != nil {
		return err
	}
	tmp := dst + ".lock"
	f, err := s.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = s.root.Remove(tmp) }()
	_, err = f.Write(raw)
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return denied
	}
	if err = s.root.Link(tmp, dst); err != nil {
		return err
	}
	return nil
}
