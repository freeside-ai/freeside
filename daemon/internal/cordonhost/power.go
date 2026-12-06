package cordonhost

import (
	"log/slog"
	"sync"
)

type awakeHolder struct {
	logger  *slog.Logger
	prevent func() (func() error, error)

	mu      sync.Mutex
	holds   int
	release func() error
}

func (a *awakeHolder) hold() func() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.holds++
	if a.holds == 1 {
		prevent := a.prevent
		if prevent == nil {
			prevent = preventIdleSleep
		}
		release, err := prevent()
		if err != nil {
			a.logger.Warn("cordon host: keep the host awake", "error", err)
		}
		a.release = release
	}
	var once sync.Once
	return func() { once.Do(a.drop) }
}

func (a *awakeHolder) drop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.holds--
	if a.holds > 0 || a.release == nil {
		return
	}
	if err := a.release(); err != nil {
		a.logger.Warn("cordon host: release the power assertion", "error", err)
	}
	a.release = nil
}
