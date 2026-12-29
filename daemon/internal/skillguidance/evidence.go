package skillguidance

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/atomicfile"
	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

type Observation struct {
	Policy, Snapshot, Previous, Admission   domain.Digest
	Generation                              domain.Digest
	Boundary                                string
	Checked                                 time.Time
	Held, Incompatible, Offline, RolledBack bool
	Checking                                bool
	RecoveryBoundary                        string
	Decision                                *Authorization
}

type Vault string

func (v Vault) read(name string) ([]byte, error) {
	root, err := os.OpenRoot(string(v))
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.ReadFile(name)
}

func (v Vault) put(value any) (domain.Digest, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	id := contentaddr.Sum(data)
	file := filepath.Join(string(v), contentaddr.Hex(id))
	if err := atomicfile.WriteFileNoReplace(file, data, 0o600); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		existing, err := v.read(contentaddr.Hex(id))
		if err != nil || contentaddr.Sum(existing) != id {
			return "", ErrInvalid
		}
	}
	return domain.Digest(id), nil
}

func (v Vault) load(id domain.Digest, out any) error {
	if !contentaddr.Valid(string(id)) {
		return ErrInvalid
	}
	data, err := v.read(contentaddr.Hex(string(id)))
	if err != nil || contentaddr.Sum(data) != string(id) {
		return ErrInvalid
	}
	return strictjson.Decode(data, out, strictjson.RejectInvalidUTF8, 1<<20)
}

func (v Vault) Enroll(p Policy, pin domain.Digest) error {
	source, err := p.Source()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(string(v), 0o700); err != nil {
		return err
	}
	id, err := v.put(p)
	if err != nil {
		return err
	}
	if id != source.VersionPolicy {
		return ErrInvalid
	}
	return v.Save(Observation{Policy: id, Snapshot: pin, Boundary: p.Anchor, Held: true})
}

func (v Vault) Policy(source domain.AutomationSource) (Policy, error) {
	var p Policy
	if err := v.load(source.VersionPolicy, &p); err != nil {
		return p, err
	}
	expected, err := p.Source()
	if err != nil || expected != source {
		return p, ErrInvalid
	}
	return p, nil
}

func (v Vault) selector(policy, pin domain.Digest) string {
	return contentaddr.Hex(string(policy)) + "." + contentaddr.Hex(string(pin))
}

func (v Vault) Save(o Observation) error {
	id, err := v.put(o)
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(filepath.Join(string(v), v.selector(o.Policy, o.Snapshot)), []byte(id), 0o600)
}

func (v Vault) Read(policy, pin domain.Digest) (Observation, domain.Digest, error) {
	var o Observation
	if !contentaddr.Valid(string(policy)) || !contentaddr.Valid(string(pin)) {
		return o, "", ErrInvalid
	}
	data, err := v.read(v.selector(policy, pin))
	if err != nil {
		return o, "", ErrInvalid
	}
	id := domain.Digest(data)
	if v.load(id, &o) != nil || o.Policy != policy || o.Snapshot != pin {
		return o, "", ErrInvalid
	}
	return o, id, nil
}

func (v Vault) Admit(o Observation, r Receipt) error {
	id, err := v.put(r)
	if err != nil {
		return err
	}
	o.Admission = id
	return v.Save(o)
}

func (v Vault) Receipt(o Observation) (Receipt, error) {
	var r Receipt
	if v.load(o.Admission, &r) != nil || r.Snapshot != o.Snapshot || len(r.History) == 0 {
		return r, ErrInvalid
	}
	return r, nil
}

func (r Receipt) Fresh(epoch string, now time.Time) bool {
	return r.Epoch == epoch && !now.Before(r.Verified) && now.Before(r.Expires)
}
