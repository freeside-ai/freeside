package strictjson

import (
	"bytes"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"unicode/utf8"
)

type UTF8Policy string

const (
	RejectInvalidUTF8   UTF8Policy = "reject_invalid"
	TolerateInvalidUTF8 UTF8Policy = "tolerate_invalid"
)

var AllUTF8Policies = []UTF8Policy{RejectInvalidUTF8, TolerateInvalidUTF8}

func (p UTF8Policy) valid() bool {
	switch p {
	case RejectInvalidUTF8, TolerateInvalidUTF8:
		return true
	default:
		return false
	}
}

type Limit int64

const NoLimit Limit = -1

var (
	ErrInvalidUTF8       = errors.New("strictjson: input is not valid UTF-8")
	ErrLimitExceeded     = errors.New("strictjson: input exceeds the byte limit")
	ErrInvalidLimit      = errors.New("strictjson: invalid byte limit")
	ErrInvalidUTF8Policy = errors.New("strictjson: invalid UTF-8 policy")
	ErrTrailingData      = errors.New("strictjson: trailing data after the JSON value")
	ErrDuplicateName     = errors.New("strictjson: duplicate object member name")
)

func Decode(data []byte, dst any, policy UTF8Policy, max Limit) error {
	return decodeBytes(data, dst, policy, max, false)
}

func DecodeReader(r io.Reader, dst any, policy UTF8Policy, max Limit) error {
	if err := validateArguments(policy, max); err != nil {
		return err
	}
	data, err := readAll(r, max)
	if err != nil {
		return err
	}
	return decodeBytes(data, dst, policy, NoLimit, false)
}

func DecodeAllowingUnknownFields(data []byte, dst any, policy UTF8Policy, max Limit) error {
	return decodeBytes(data, dst, policy, max, true)
}

func DecodeReaderAllowingUnknownFields(r io.Reader, dst any, policy UTF8Policy, max Limit) error {
	if err := validateArguments(policy, max); err != nil {
		return err
	}
	data, err := readAll(r, max)
	if err != nil {
		return err
	}
	return decodeBytes(data, dst, policy, NoLimit, true)
}

func decodeBytes(data []byte, dst any, policy UTF8Policy, max Limit, allowUnknown bool) error {
	if err := validateArguments(policy, max); err != nil {
		return err
	}
	if max != NoLimit && Limit(len(data)) > max {
		return fmt.Errorf("%w: got %d bytes, limit %d", ErrLimitExceeded, len(data), max)
	}
	if policy == RejectInvalidUTF8 && !utf8.Valid(data) {
		return ErrInvalidUTF8
	}

	options := json.JoinOptions(
		jsonv1.DefaultOptionsV1(),
		jsonv1.ReportErrorsWithLegacySemantics(false),
		jsontext.AllowDuplicateNames(false),
		jsontext.AllowInvalidUTF8(policy == TolerateInvalidUTF8),
		json.RejectUnknownMembers(!allowUnknown),
	)
	decoder := jsontext.NewDecoder(bytes.NewReader(data), options)
	if err := json.UnmarshalDecode(decoder, dst, options); err != nil {
		if errors.Is(err, jsontext.ErrDuplicateName) {
			return fmt.Errorf("%w: %w", ErrDuplicateName, err)
		}
		return err
	}
	if _, err := decoder.ReadToken(); err == nil {
		return ErrTrailingData
	} else if !errors.Is(err, io.EOF) {
		return fmt.Errorf("%w: %w", ErrTrailingData, err)
	}
	return nil
}

func readAll(r io.Reader, max Limit) ([]byte, error) {
	if err := validateLimit(max); err != nil {
		return nil, err
	}
	if max == NoLimit {
		return io.ReadAll(r)
	}
	if max == Limit(math.MaxInt64) {
		return io.ReadAll(r)
	}
	limited := &io.LimitedReader{R: r, N: int64(max) + 1}
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if Limit(len(data)) > max {
		return nil, fmt.Errorf("%w: limit %d", ErrLimitExceeded, max)
	}
	return data, nil
}

func validateLimit(max Limit) error {
	if max == NoLimit || max > 0 {
		return nil
	}
	return fmt.Errorf("%w: %d", ErrInvalidLimit, max)
}

func validateArguments(policy UTF8Policy, max Limit) error {
	if !policy.valid() {
		return fmt.Errorf("%w: %q", ErrInvalidUTF8Policy, policy)
	}
	if err := validateLimit(max); err != nil {
		return err
	}
	return nil
}
