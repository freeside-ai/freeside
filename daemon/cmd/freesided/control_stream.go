package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/strictjson"
)

type controlStream struct {
	route       string
	name        string
	unavailable error
	dialFailed  error
}

func (p *pairingControl) streamControlRun(
	w http.ResponseWriter, cmdCtx context.Context, run func(ctx context.Context, out *bytes.Buffer, stream io.Writer) error,
) {
	runCtx, cancelRun := context.WithCancel(cmdCtx)
	defer cancelRun()

	rc := http.NewResponseController(w)
	setWriteDeadline := p.onboardDeps.setWriteDeadline
	if setWriteDeadline == nil {
		setWriteDeadline = (*http.ResponseController).SetWriteDeadline
	}
	deadlines := newOnboardWriteDeadline(
		func() bool { return cmdCtx.Err() != nil },
		p.onboardDeps.cancelWriteGrace,
		func(t time.Time) error { return setWriteDeadline(rc, t) },
		nil,
	)
	stopDeadline := context.AfterFunc(cmdCtx, deadlines.onCancel)
	defer func() {
		stopDeadline()
		deadlines.close()
	}()

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	deadlines.beforeWrite()
	if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}

	stream := &onboardStreamWriter{
		w:           w,
		flush:       rc.Flush,
		beforeWrite: deadlines.beforeWrite,
		cancel:      cancelRun,
	}
	var out bytes.Buffer
	runErr := run(runCtx, &out, stream)
	var result commandOutput
	if out.Len() > 8<<20 {
		result.Error = "command output exceeds control limit"
	} else {
		result.Output = out.String()
		if runErr != nil {
			result.Error = runErr.Error()
			result.Kind = controlErrorKind(runErr)
		}
	}
	stream.writeResult(result)
}

func callControlStream(
	ctx context.Context, client *controlClient, stream controlStream, args []string, stdout, stderr io.Writer,
) error {
	body, err := json.Marshal(args)
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(controlEnvelope{DBPath: client.dbPath, Payload: body})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://daemon-control"+stream.route, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.http.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: %w", stream.dialFailed, err)
	}
	defer response.Body.Close() //nolint:errcheck // response is complete before return
	if response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusMethodNotAllowed {
		return stream.unavailable
	}
	if response.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		var remote controlError
		if err := strictjson.Decode(respBody, &remote, strictjson.RejectInvalidUTF8, 4096); err == nil && remote.Message != "" {
			return remoteControlError{message: remote.Message, cause: controlErrorCause(remote.Kind)}
		}
		return fmt.Errorf("daemon control refused request (HTTP %d): %s", response.StatusCode, bytes.TrimSpace(respBody))
	}
	reader := bufio.NewReader(response.Body)
	for {
		line, readErr := reader.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var event onboardStreamEvent
			if err := strictjson.Decode(trimmed, &event, strictjson.RejectInvalidUTF8, 20<<20); err != nil {
				return fmt.Errorf("decode daemon %s stream: %w", stream.name, err)
			}
			if event.Stderr != "" {
				if _, err := io.WriteString(stderr, event.Stderr); err != nil {
					return err
				}
			}
			if event.Result != nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(reader, 16))
				if _, err := io.WriteString(stdout, event.Result.Output); err != nil {
					return err
				}
				if event.Result.Error != "" {
					return remoteControlError{message: event.Result.Error, cause: controlErrorCause(event.Result.Kind)}
				}
				return nil
			}
		}
		if readErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(readErr, io.EOF) {
				return fmt.Errorf("running daemon closed the %s stream before completing", stream.name)
			}
			return fmt.Errorf("read daemon %s stream: %w", stream.name, readErr)
		}
	}
}
