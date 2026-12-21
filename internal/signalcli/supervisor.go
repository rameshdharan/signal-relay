package signalcli

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

type SupervisorConfig struct {
	Binary           string
	ConfigDir        string
	SocketPath       string
	TCPAddr          string
	SendReadReceipts bool
}

// Supervisor runs and automatically restarts a managed `signal-cli daemon` subprocess.
type Supervisor struct {
	cfg    SupervisorConfig
	logger *slog.Logger

	mu       sync.Mutex
	cmd      *exec.Cmd
	running  bool
	lastErr  string
	cancel   context.CancelFunc
	loopDone chan struct{}
}

func NewSupervisor(cfg SupervisorConfig, logger *slog.Logger) *Supervisor {
	if cfg.Binary == "" {
		cfg.Binary = "signal-cli"
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Supervisor{cfg: cfg, logger: logger}
}

func (s *Supervisor) Start(ctx context.Context) {
	loopCtx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.cancel = cancel
	s.loopDone = make(chan struct{})
	s.mu.Unlock()

	go s.run(loopCtx)
}

func (s *Supervisor) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	done := s.loopDone
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

func (s *Supervisor) Status() (running bool, lastErr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running, s.lastErr
}

func (s *Supervisor) run(ctx context.Context) {
	defer close(s.loopDone)

	backoff := 1 * time.Second
	maxBackoff := 30 * time.Second

	for {
		if ctx.Err() != nil {
			return
		}

		useTCP := s.cfg.TCPAddr != ""
		if !useTCP {
			if err := os.MkdirAll(filepath.Dir(s.cfg.SocketPath), 0o700); err != nil {
				s.setState(false, err.Error())
				s.logger.Error("create signal-cli socket dir", "err", err)
				if !sleepCtx(ctx, backoff) {
					return
				}
				backoff = min(backoff*2, maxBackoff)
				continue
			}
			_ = os.Remove(s.cfg.SocketPath)
		}

		args := make([]string, 0, 8)
		if s.cfg.ConfigDir != "" {
			args = append(args, "--config", s.cfg.ConfigDir)
		}
		// Run in multi-account daemon mode so unlinked bootstrap (startLink/finishLink) works without restart.
		if useTCP {
			args = append(args, "daemon", "--tcp", s.cfg.TCPAddr, "--no-receive-stdout")
		} else {
			args = append(args, "daemon", "--socket", s.cfg.SocketPath, "--no-receive-stdout")
		}
		if s.cfg.SendReadReceipts {
			args = append(args, "--send-read-receipts")
		}

		cmd := exec.Command(s.cfg.Binary, args...)
		stderr, _ := cmd.StderrPipe()
		stdout, _ := cmd.StdoutPipe()

		startTime := time.Now()
		if err := cmd.Start(); err != nil {
			s.setState(false, err.Error())
			s.logger.Error("failed to start signal-cli daemon", "binary", s.cfg.Binary, "err", err)
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		}

		s.mu.Lock()
		s.cmd = cmd
		s.running = true
		s.lastErr = ""
		s.mu.Unlock()

		endpoint := s.cfg.SocketPath
		if useTCP {
			endpoint = s.cfg.TCPAddr
		}
		s.logger.Info("started signal-cli daemon", "pid", cmd.Process.Pid, "endpoint", endpoint)

		go s.streamLogs("stderr", stderr)
		go s.streamLogs("stdout", stdout)

		waitCh := make(chan error, 1)
		go func() {
			waitCh <- cmd.Wait()
		}()

		select {
		case <-ctx.Done():
			if runtime.GOOS == "windows" {
				_ = cmd.Process.Kill()
				<-waitCh
			} else {
				_ = cmd.Process.Signal(os.Interrupt)
				select {
				case <-waitCh:
				case <-time.After(5 * time.Second):
					_ = cmd.Process.Kill()
					<-waitCh
				}
			}
			if !useTCP && s.cfg.SocketPath != "" {
				_ = os.Remove(s.cfg.SocketPath)
			}
			s.setState(false, "")
			return

		case err := <-waitCh:
			errMsg := ""
			if err != nil {
				errMsg = err.Error()
			}
			s.setState(false, errMsg)
			s.logger.Warn("signal-cli daemon exited", "err", err)
			// Reset backoff if the process stayed up cleanly for >30s
			if time.Since(startTime) > 30*time.Second {
				backoff = 1 * time.Second
			}
			if !sleepCtx(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, maxBackoff)
		}
	}
}

func (s *Supervisor) setState(running bool, lastErr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running = running
	s.lastErr = lastErr
	if !running {
		s.cmd = nil
	}
}

func (s *Supervisor) streamLogs(stream string, r io.ReadCloser) {
	if r == nil {
		return
	}
	defer r.Close()
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		s.logger.Debug("signal-cli", "stream", stream, "line", sc.Text())
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
