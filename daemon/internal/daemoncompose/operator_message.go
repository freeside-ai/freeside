package daemoncompose

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
	"github.com/freeside-ai/freeside/daemon/internal/exec"
	"github.com/freeside-ai/freeside/daemon/internal/exec/stage"
	"github.com/freeside-ai/freeside/daemon/internal/store"
)

type messageDriver interface {
	SendMessage(ctx context.Context, id domain.InvocationID, ordinal int64, commandID, text string) error
}

type writerMessageSender struct {
	driver messageDriver
	noRun  domain.OperatorMessageRefusal
}

func (s writerMessageSender) OfferWriterMessage(
	ctx context.Context, m domain.OperatorMessage,
) (*domain.OperatorMessageRefusal, error) {
	err := s.driver.SendMessage(ctx, m.InvocationID, m.Ordinal, m.CommandID, m.Text)
	refusal, ok := messageRefusal(err, s.noRun)
	if !ok {
		return nil, err
	}
	return refusal, nil
}

func messageRefusal(err error, noRun domain.OperatorMessageRefusal) (*domain.OperatorMessageRefusal, bool) {
	var refusal domain.OperatorMessageRefusal
	switch {
	case err == nil:
		return nil, true
	case errors.Is(err, stage.ErrCordonRunEnded):
		refusal = domain.OperatorMessageRefusalRunEnded
	case errors.Is(err, stage.ErrCordonInputClosed):
		refusal = domain.OperatorMessageRefusalInputClosed
	case errors.Is(err, stage.ErrCordonNotStreamed):
		refusal = domain.OperatorMessageRefusalNotStreamed
	case errors.Is(err, stage.ErrCordonNotTaken):
		refusal = domain.OperatorMessageRefusalNotTaken
	case errors.Is(err, stage.ErrCordonNotStarted), errors.Is(err, exec.ErrUnknownInvocation):
		refusal = domain.OperatorMessageRefusalNotStarted
	case errors.Is(err, stage.ErrCordonNoRun):
		refusal = noRun
	default:
		return nil, false
	}
	return &refusal, true
}

func settleOperatorMessages(
	ctx context.Context, st *store.Store, driver messageDriver, now func() time.Time, logger *slog.Logger,
) error {
	var pending []domain.OperatorMessage
	if err := st.Read(ctx, func(tx *store.ReadTx) error {
		var err error
		pending, err = tx.UnsettledOperatorMessages(ctx)
		return err
	}); err != nil {
		return err
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	sender := writerMessageSender{driver: driver, noRun: domain.OperatorMessageRefusalDeliveryUnknown}
	for _, m := range pending {
		refusal, err := sender.OfferWriterMessage(ctx, m)
		if err != nil {
			logger.Warn("operator message left recorded after restart",
				"command_id", m.CommandID, "invocation_id", m.InvocationID, "ordinal", m.Ordinal, "error", err)
			continue
		}
		if err := st.WriteInternal(ctx, func(tx *store.InternalTx) error {
			_, err := tx.SettleOperatorMessage(ctx, m.CommandID, refusal, startupNow(now))
			return err
		}); err != nil {
			logger.Warn("operator message settle failed after restart",
				"command_id", m.CommandID, "invocation_id", m.InvocationID, "ordinal", m.Ordinal, "error", err)
		}
	}
	return nil
}
