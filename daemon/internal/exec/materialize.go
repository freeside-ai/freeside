package exec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/freeside-ai/freeside/daemon/internal/contentaddr"
	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type InputSource interface {
	OpenContext(context.Context, domain.Digest) (io.ReadCloser, error)
}

type MaterializerOptions struct {
	MaxInputBytes int64
	MaxTotalBytes int64
}

const (
	ProductionMaxInputBytes      = int64(4 << 20)
	ProductionMaxTotalInputBytes = int64(32 << 20)
)

type Materializer struct {
	source InputSource
	opts   MaterializerOptions
}

type StageInputLoader func(context.Context) (StageInputs, error)

type MaterializedStageDriver interface {
	StartWithInputs(
		context.Context, domain.InvocationID, StartSpec, StageInputLoader,
	) error
	Inspect(context.Context, domain.InvocationID) (Inspection, error)
	Stream(context.Context, domain.InvocationID) (io.ReadCloser, error)
	Cancel(context.Context, domain.InvocationID) error
	Collect(context.Context, domain.InvocationID) (StageResult, error)
}

type MaterializingStageDriver struct {
	materializer *Materializer
	driver       MaterializedStageDriver
}

var _ StageDriver = (*MaterializingStageDriver)(nil)

func NewMaterializer(source InputSource, opts MaterializerOptions) (*Materializer, error) {
	switch {
	case source == nil:
		return nil, ErrInputSourceMissing
	case opts.MaxInputBytes <= 0:
		return nil, fmt.Errorf("materializer max input bytes %d: %w",
			opts.MaxInputBytes, ErrInputLimitInvalid)
	case opts.MaxTotalBytes <= 0:
		return nil, fmt.Errorf("materializer max total bytes %d: %w",
			opts.MaxTotalBytes, ErrInputLimitInvalid)
	}
	return &Materializer{source: source, opts: opts}, nil
}

func NewMaterializingStageDriver(
	materializer *Materializer, driver MaterializedStageDriver,
) (*MaterializingStageDriver, error) {
	if materializer == nil {
		return nil, ErrMaterializerMissing
	}
	if driver == nil {
		return nil, ErrMaterializedDriverMissing
	}
	return &MaterializingStageDriver{materializer: materializer, driver: driver}, nil
}

func (d *MaterializingStageDriver) Start(
	ctx context.Context, id domain.InvocationID, spec StartSpec,
) error {
	err := d.driver.StartWithInputs(ctx, id, spec, func(ctx context.Context) (StageInputs, error) {
		inputs, err := d.materializer.Materialize(ctx, spec)
		if err != nil {
			return StageInputs{}, err
		}
		if err := ctx.Err(); err != nil {
			return StageInputs{}, fmt.Errorf("materialized inputs canceled: %w",
				errors.Join(ErrInputUnavailable, err))
		}
		return inputs, nil
	})
	if err != nil {
		return fmt.Errorf("start invocation %s: %w", id, err)
	}
	return nil
}

func (d *MaterializingStageDriver) Inspect(
	ctx context.Context, id domain.InvocationID,
) (Inspection, error) {
	return d.driver.Inspect(ctx, id)
}

func (d *MaterializingStageDriver) Stream(
	ctx context.Context, id domain.InvocationID,
) (io.ReadCloser, error) {
	return d.driver.Stream(ctx, id)
}

func (d *MaterializingStageDriver) Cancel(
	ctx context.Context, id domain.InvocationID,
) error {
	return d.driver.Cancel(ctx, id)
}

func (d *MaterializingStageDriver) Collect(
	ctx context.Context, id domain.InvocationID,
) (StageResult, error) {
	return d.driver.Collect(ctx, id)
}

type MaterializedContent struct {
	digest domain.Digest
	body   []byte
}

func (c MaterializedContent) Digest() domain.Digest { return c.digest }

func (c MaterializedContent) Bytes() []byte { return slices.Clone(c.body) }

func (c MaterializedContent) Reader() io.Reader { return bytes.NewReader(c.body) }

type StageInputs struct {
	digest             domain.Digest
	specification      MaterializedContent
	promptPackage      MaterializedContent
	policy             MaterializedContent
	vendorInstructions *MaterializedVendorInstructions
	conversation       *MaterializedContent
	priorArtifacts     []MaterializedContent
	imageInputs        []MaterializedContent
	attachments        []MaterializedAttachment
}

type MaterializedAttachment struct {
	name      domain.TaskAttachmentName
	mediaType domain.TaskAttachmentMediaType
	content   MaterializedContent
}

func (a MaterializedAttachment) Name() domain.TaskAttachmentName { return a.name }

func (a MaterializedAttachment) MediaType() domain.TaskAttachmentMediaType {
	return a.mediaType
}

func (a MaterializedAttachment) SizeBytes() int64 { return int64(len(a.content.body)) }

func (a MaterializedAttachment) Content() MaterializedContent { return a.content }

type MaterializedVendorInstructions struct {
	vendor   domain.AgentVendor
	delivery domain.VendorInstructionDelivery
	content  *MaterializedContent
}

func (i MaterializedVendorInstructions) Vendor() domain.AgentVendor { return i.vendor }

func (i MaterializedVendorInstructions) Delivery() domain.VendorInstructionDelivery {
	return i.delivery
}

func (i MaterializedVendorInstructions) Content() (MaterializedContent, bool) {
	if i.content == nil {
		return MaterializedContent{}, false
	}
	return *i.content, true
}

func (s StageInputs) Digest() domain.Digest { return s.digest }

func (s StageInputs) Specification() MaterializedContent { return s.specification }

func (s StageInputs) PromptPackage() MaterializedContent { return s.promptPackage }

func (s StageInputs) Policy() MaterializedContent { return s.policy }

func (s StageInputs) VendorInstructions() (MaterializedVendorInstructions, bool) {
	if s.vendorInstructions == nil {
		return MaterializedVendorInstructions{}, false
	}
	return *s.vendorInstructions, true
}

func (s StageInputs) ConversationPrefix() (MaterializedContent, bool) {
	if s.conversation == nil {
		return MaterializedContent{}, false
	}
	return *s.conversation, true
}

func (s StageInputs) PriorArtifacts() []MaterializedContent {
	return slices.Clone(s.priorArtifacts)
}

func (s StageInputs) ImageInputs() []MaterializedContent {
	return slices.Clone(s.imageInputs)
}

func (s StageInputs) Attachments() []MaterializedAttachment {
	return slices.Clone(s.attachments)
}

func (m *Materializer) Materialize(ctx context.Context, spec StartSpec) (StageInputs, error) {
	if spec.StageInputs == nil {
		return StageInputs{}, ErrStageInputsMissing
	}
	snapshot := *spec.StageInputs
	if spec.StageInputs.VendorInstructions != nil {
		vendor := *spec.StageInputs.VendorInstructions
		if spec.StageInputs.VendorInstructions.Digest != nil {
			digest := *spec.StageInputs.VendorInstructions.Digest
			vendor.Digest = &digest
		}
		snapshot.VendorInstructions = &vendor
	}
	if spec.StageInputs.ConversationDigest != nil {
		digest := *spec.StageInputs.ConversationDigest
		snapshot.ConversationDigest = &digest
	}
	snapshot.PriorArtifactDigests = slices.Clone(spec.StageInputs.PriorArtifactDigests)
	snapshot.ImageInputDigests = slices.Clone(spec.StageInputs.ImageInputDigests)
	snapshot.Attachments = slices.Clone(spec.StageInputs.Attachments)
	if err := snapshot.Validate(); err != nil {
		return StageInputs{}, fmt.Errorf("materialize stage inputs: %w", err)
	}
	if snapshot.InputDigest != spec.InputDigest ||
		snapshot.SpecificationDigest != spec.SpecDigest ||
		snapshot.PolicyDigest != spec.PolicyDigest {
		return StageInputs{}, fmt.Errorf("materialize stage inputs: start spec disagrees with snapshot: %w",
			domain.ErrParentKeyMismatch)
	}

	remaining := m.opts.MaxTotalBytes
	load := func(role string, digest domain.Digest) (MaterializedContent, error) {
		content, err := m.load(ctx, role, digest, min(m.opts.MaxInputBytes, remaining))
		if err != nil {
			return MaterializedContent{}, err
		}
		remaining -= int64(len(content.body))
		return content, nil
	}

	specification, err := load("specification", snapshot.SpecificationDigest)
	if err != nil {
		return StageInputs{}, err
	}
	prompt, err := load("prompt package", snapshot.PromptPackageDigest)
	if err != nil {
		return StageInputs{}, err
	}
	policy, err := load("policy", snapshot.PolicyDigest)
	if err != nil {
		return StageInputs{}, err
	}
	var vendorInstructions *MaterializedVendorInstructions
	if snapshot.VendorInstructions != nil {
		vendorInstructions = &MaterializedVendorInstructions{
			vendor:   snapshot.VendorInstructions.Vendor,
			delivery: snapshot.VendorInstructions.Delivery,
		}
		if snapshot.VendorInstructions.Digest != nil {
			content, err := load(
				"vendor instructions", *snapshot.VendorInstructions.Digest,
			)
			if err != nil {
				return StageInputs{}, err
			}
			vendorInstructions.content = &content
		}
	}
	var conversation *MaterializedContent
	if snapshot.ConversationDigest != nil {
		content, err := load("conversation prefix", *snapshot.ConversationDigest)
		if err != nil {
			return StageInputs{}, err
		}
		conversation = &content
	}
	prior, err := materializeMany(load, "prior artifact", snapshot.PriorArtifactDigests)
	if err != nil {
		return StageInputs{}, err
	}
	images, err := materializeMany(load, "image input", snapshot.ImageInputDigests)
	if err != nil {
		return StageInputs{}, err
	}
	attachments, err := m.loadAttachments(ctx, snapshot.Attachments)
	if err != nil {
		return StageInputs{}, err
	}
	return StageInputs{
		digest: snapshot.ID, specification: specification, promptPackage: prompt,
		policy: policy, vendorInstructions: vendorInstructions, conversation: conversation,
		priorArtifacts: prior, imageInputs: images, attachments: attachments,
	}, nil
}

func (m *Materializer) loadAttachments(
	ctx context.Context, list []domain.StageInputAttachment,
) ([]MaterializedAttachment, error) {
	if len(list) == 0 {
		return nil, nil
	}
	out := make([]MaterializedAttachment, 0, len(list))
	for i, a := range list {
		role := fmt.Sprintf("attachment[%d]", i)
		content, err := m.load(ctx, role, a.Digest, a.SizeBytes)
		if err != nil {
			return nil, err
		}
		if got := int64(len(content.body)); got != a.SizeBytes {
			return nil, fmt.Errorf("materialize %s %s: body is %d bytes, admitted %d: %w",
				role, a.Digest, got, a.SizeBytes, ErrInputDigestMismatch)
		}
		out = append(out, MaterializedAttachment{
			name: a.Name, mediaType: a.MediaType, content: content,
		})
	}
	return out, nil
}

func materializeMany(
	load func(string, domain.Digest) (MaterializedContent, error),
	role string,
	digests []domain.Digest,
) ([]MaterializedContent, error) {
	out := make([]MaterializedContent, 0, len(digests))
	for i, digest := range digests {
		content, err := load(fmt.Sprintf("%s[%d]", role, i), digest)
		if err != nil {
			return nil, err
		}
		out = append(out, content)
	}
	return out, nil
}

func (m *Materializer) load(
	ctx context.Context, role string, digest domain.Digest, limit int64,
) (MaterializedContent, error) {
	if !contentaddr.Valid(string(digest)) {
		return MaterializedContent{}, fmt.Errorf("materialize %s digest %q: %w",
			role, digest, ErrInputDigestInvalid)
	}
	body, err := m.source.OpenContext(ctx, digest)
	if err != nil {
		return MaterializedContent{}, fmt.Errorf("materialize %s %s: %w", role, digest, err)
	}
	if body == nil {
		return MaterializedContent{}, fmt.Errorf("materialize %s %s: %w",
			role, digest, ErrInputBodyMissing)
	}
	if err := ctx.Err(); err != nil {
		closeErr := body.Close()
		return MaterializedContent{}, fmt.Errorf("materialize %s %s: %w",
			role, digest, errors.Join(ErrInputUnavailable, err, closeErr))
	}
	content, readErr := io.ReadAll(io.LimitReader(contextReader{ctx: ctx, reader: body}, limit+1))
	closeErr := body.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return MaterializedContent{}, fmt.Errorf("materialize %s %s: %w",
			role, digest, errors.Join(ErrInputUnavailable, err))
	}
	if int64(len(content)) > limit {
		return MaterializedContent{}, fmt.Errorf("materialize %s %s exceeds byte limit: %w",
			role, digest, ErrInputTooLarge)
	}
	got := domain.Digest(contentaddr.Sum(content))
	if got != digest {
		return MaterializedContent{}, fmt.Errorf("materialize %s: body hashes to %s, want %s: %w",
			role, got, digest, ErrInputDigestMismatch)
	}
	return MaterializedContent{digest: digest, body: content}, nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.reader.Read(p)
	if ctxErr := r.ctx.Err(); ctxErr != nil {
		return n, errors.Join(err, ctxErr)
	}
	return n, err
}
