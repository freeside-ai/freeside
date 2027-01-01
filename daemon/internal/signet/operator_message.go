package signet

import (
	"context"
	"errors"
	"fmt"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type SendWriterMessagePayload struct {
	RunID        domain.RunID        `json:"run_id"`
	InvocationID domain.InvocationID `json:"invocation_id"`
	Text         string              `json:"text"`
}

type WriterMessageSender interface {
	OfferWriterMessage(ctx context.Context, m domain.OperatorMessage) (*domain.OperatorMessageRefusal, error)
}

func WithWriterMessages(sender func() WriterMessageSender) Option {
	return func(s *Service) { s.writerMessages = sender }
}

var ErrWriterMessageUnavailable = errors.New("writer messages are not available")

var ErrNotACordonedWriter = errors.New("invocation is not a cordoned writer of the run")

func (s *Service) sendWriterMessage(ctx context.Context, in ClientCommand) (CommandResult, error) {
	if !in.operatorArmOnly() {
		return CommandResult{}, fmt.Errorf("submit command %q: %w", in.CommandID, ErrInvalidOperatorCommandPayload)
	}
	p := in.SendWriterMessage
	request := domain.OperatorMessageRequest{
		CommandID: in.CommandID, Sender: "device:" + string(in.DeviceID),
		RunID: p.RunID, InvocationID: p.InvocationID, Text: p.Text,
	}
	m, revision, err := s.sendOperatorMessage(ctx, request, func(tx *store.WriteTx) error {
		return gateActiveCommandSender(ctx, &tx.ReadTx, in.DeviceID, domain.CommandKindSendWriterMessage)
	})
	if err != nil {
		return CommandResult{}, fmt.Errorf("submit command %q: %w", in.CommandID, err)
	}
	return CommandResult{OperatorMessage: &m, Revision: revision}, nil
}

func (s *Service) SendOperatorMessage(
	ctx context.Context, request domain.OperatorMessageRequest,
) (domain.OperatorMessage, error) {
	m, _, err := s.sendOperatorMessage(ctx, request, nil)
	return m, err
}

func (s *Service) sendOperatorMessage(
	ctx context.Context, request domain.OperatorMessageRequest, gate func(*store.WriteTx) error,
) (domain.OperatorMessage, int64, error) {
	if err := request.Validate(); err != nil {
		return domain.OperatorMessage{}, 0, err
	}
	var m domain.OperatorMessage
	var sender WriterMessageSender
	err := s.store.Write(ctx, func(tx *store.WriteTx) error {
		if gate != nil {
			if err := gate(tx); err != nil {
				return err
			}
		}
		if old, err := tx.GetOperatorMessage(ctx, request.CommandID); err == nil {
			if old.OperatorMessageRequest != request {
				return fmt.Errorf("command %q: %w", request.CommandID, store.ErrImmutableConflict)
			}
			m = old
			return errReplay
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err := tx.RequireCommandIDFree(ctx, request.CommandID); err != nil {
			return err
		}
		if s.writerMessages != nil {
			sender = s.writerMessages()
		}
		if sender == nil {
			return ErrWriterMessageUnavailable
		}
		if err := requireCordonedWriter(ctx, &tx.ReadTx, request.RunID, request.InvocationID); err != nil {
			return err
		}
		var err error
		m, err = tx.RecordOperatorMessage(ctx, request, s.now().UTC())
		return err
	})
	switch {
	case errors.Is(err, errReplay):
		return s.withRevision(ctx, m)
	case err != nil:
		return domain.OperatorMessage{}, 0, err
	}
	deliveryCtx := context.WithoutCancel(ctx)
	refusal, err := sender.OfferWriterMessage(deliveryCtx, m)
	if err != nil {
		s.logger.Warn("operator message left recorded; the next start offers it again",
			"command_id", m.CommandID, "invocation_id", m.InvocationID, "ordinal", m.Ordinal, "error", err)
		return s.withRevision(ctx, m)
	}
	if err := s.store.WriteInternal(deliveryCtx, func(tx *store.InternalTx) error {
		var err error
		m, err = tx.SettleOperatorMessage(deliveryCtx, m.CommandID, refusal, s.now().UTC())
		return err
	}); err != nil {
		return domain.OperatorMessage{}, 0, err
	}
	return s.withRevision(ctx, m)
}

func (s *Service) withRevision(ctx context.Context, m domain.OperatorMessage) (domain.OperatorMessage, int64, error) {
	state, err := s.store.ServerState(ctx)
	if err != nil {
		return domain.OperatorMessage{}, 0, err
	}
	return m, state.Revision, nil
}

func requireCordonedWriter(ctx context.Context, tx *store.ReadTx, runID domain.RunID, id domain.InvocationID) error {
	run, err := visibleRun(ctx, tx, runID)
	if err != nil {
		return err
	}
	admission, err := tx.GetExecutionAdmissionRecord(ctx, id)
	if err != nil {
		return err
	}
	if admission.RunID != runID {
		return fmt.Errorf("invocation %s is admitted for another run: %w", id, store.ErrNotFound)
	}
	if !recordedWriter(run, id) || admission.Backend != string(domain.BackendCordonedHostProcess) {
		return fmt.Errorf("invocation %s: %w", id, ErrNotACordonedWriter)
	}
	return nil
}
