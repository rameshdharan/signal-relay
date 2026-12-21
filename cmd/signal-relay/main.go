package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/signal-relay/signal-relay/internal/api"
	"github.com/signal-relay/signal-relay/internal/auth"
	"github.com/signal-relay/signal-relay/internal/config"
	"github.com/signal-relay/signal-relay/internal/importer"
	"github.com/signal-relay/signal-relay/internal/linkpreview"
	"github.com/signal-relay/signal-relay/internal/media"
	"github.com/signal-relay/signal-relay/internal/push"
	"github.com/signal-relay/signal-relay/internal/realtime"
	"github.com/signal-relay/signal-relay/internal/signalcli"
	"github.com/signal-relay/signal-relay/internal/store"
	"golang.org/x/term"
)

var version = "0.1.0"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	subcmd := os.Args[1]
	args := os.Args[2:]

	var err error
	switch subcmd {
	case "serve":
		err = cmdServe(args)
	case "init":
		err = cmdInit(args)
	case "import-desktop":
		err = cmdImportDesktop(args)
	case "link":
		err = cmdLink(args)
	case "version", "-v", "--version":
		fmt.Printf("signal-relay %s\n", version)
		return
	case "help", "-h", "--help":
		printUsage()
		return
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n\n", subcmd)
		printUsage()
		os.Exit(1)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Printf(`SignalRelay %s — Self-hosted Signal bridge & PWA server (macOS, Linux, Windows)

Usage:
  signal-relay <command> [flags]

Commands:
  init            Initialize configuration and set the admin password
  serve           Run the SignalRelay HTTP/WebSocket server & signal-cli daemon
  link            Link signal-cli to your Signal phone via CLI
  import-desktop  Import existing history & media from Signal Desktop
  version         Print version information
`, version)
}

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	cfgPath := fs.String("config", config.DefaultConfigPath(), "path to config.yaml")
	listenAddr := fs.String("listen", config.DefaultListenAddr, "HTTP listen address")
	passwordFlag := fs.String("password", "", "admin password (omit to prompt interactively)")
	account := fs.String("account", "", "optional linked Signal phone number in E.164 format")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		cfg = config.Default()
	}
	if *listenAddr != "" {
		cfg.ListenAddr = *listenAddr
	}
	if *account != "" {
		cfg.SignalCLI.Account = *account
	}

	password := *passwordFlag
	if password == "" {
		var err error
		password, err = promptPassword()
		if err != nil {
			return err
		}
	}

	hash, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	cfg.PasswordHash = hash

	if err := cfg.Save(*cfgPath); err != nil {
		return err
	}

	fmt.Printf("Saved configuration to %s\n", *cfgPath)
	fmt.Printf("Data directory: %s\n", cfg.DataDir)
	fmt.Println("Next steps:")
	fmt.Println("  1. Run: signal-relay serve")
	fmt.Println("  2. Expose over HTTPS via Tailscale Serve or Cloudflare Tunnel")
	fmt.Println("  3. Open the web UI, sign in, and scan the QR code to link Signal")
	return nil
}

func promptPassword() (string, error) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		fmt.Print("Enter new SignalRelay admin password (min 8 chars): ")
		p1, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Println()
		if err != nil {
			return "", err
		}
		fmt.Print("Confirm password: ")
		p2, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Println()
		if err != nil {
			return "", err
		}
		if string(p1) != string(p2) {
			return "", errors.New("passwords do not match")
		}
		return string(p1), nil
	}

	// Non-interactive stdin fallback
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil && len(line) == 0 {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	cfgPath := fs.String("config", config.DefaultConfigPath(), "path to config.yaml")
	listenFlag := fs.String("listen", "", "override listen address")
	devCookie := fs.Bool("dev-insecure-cookie", false, "allow non-HTTPS session cookie for localhost dev")
	debugLog := fs.Bool("debug", false, "enable debug logging")
	if err := fs.Parse(args); err != nil {
		return err
	}

	level := slog.LevelInfo
	if *debugLog {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if *listenFlag != "" {
		cfg.ListenAddr = *listenFlag
	}
	if *devCookie {
		cfg.DevInsecureCookie = true
	}

	if cfg.PasswordHash == "" && cfg.EnvPassword == "" {
		logger.Warn("no admin password configured; run 'signal-relay init' or set SIGNAL_RELAY_PASSWORD")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer st.Close()

	ms, err := media.NewStore(cfg.MediaDir(), cfg.StagingDir(), cfg.MaxUploadBytes)
	if err != nil {
		return fmt.Errorf("init media store: %w", err)
	}

	authMgr, err := auth.NewManager(st, auth.ManagerConfig{
		PasswordHash:      cfg.PasswordHash,
		EnvPassword:       cfg.EnvPassword,
		SessionTTL:        time.Duration(cfg.SessionTTLHours) * time.Hour,
		DevInsecureCookie: cfg.DevInsecureCookie,
		AllowedOrigins:    cfg.AllowedOrigins,
		TrustedProxies:    cfg.TrustedProxies,
	})
	if err != nil {
		return fmt.Errorf("init auth manager: %w", err)
	}

	hub := realtime.NewHub(st, logger)
	previewFetcher := linkpreview.NewFetcher(ms)
	pushSvc, err := push.NewService(ctx, st, hub, cfg.Push.Subject, logger)
	if err != nil {
		return fmt.Errorf("init push service: %w", err)
	}

	// Resolve linked account from config or persisted kv_meta
	account := cfg.SignalCLI.Account
	if account == "" {
		if savedAcc, err := st.GetMeta(ctx, "linked_account"); err == nil && savedAcc != "" {
			account = savedAcc
		}
	}

	var rpcClient *signalcli.Client
	var supervisor *signalcli.Supervisor
	var ingestor *signalcli.Ingestor

	if cfg.SignalCLI.Mode != "disabled" {
		network := "unix"
		address := cfg.SocketPathResolved()
		if cfg.SignalCLI.TCPAddr != "" {
			network = "tcp"
			address = cfg.SignalCLI.TCPAddr
		}

		if cfg.SignalCLI.Mode == "managed" {
			supCfg := signalcli.SupervisorConfig{
				Binary:           cfg.SignalCLI.Binary,
				ConfigDir:        cfg.SignalCLI.ConfigDir,
				SendReadReceipts: cfg.SignalCLI.SendReadReceipts,
			}
			if network == "tcp" {
				supCfg.TCPAddr = address
			} else {
				supCfg.SocketPath = address
			}
			supervisor = signalcli.NewSupervisor(supCfg, logger)
			supervisor.Start(ctx)
			defer supervisor.Stop()
		}

		rpcClient = signalcli.NewClient(network, address, account, logger)
		ingestor = signalcli.NewIngestor(st, rpcClient, ms, hub, pushSvc, logger)
		ingestor.SetLinkPreviewResolver(linkPreviewAdapter{f: previewFetcher})

		rpcClient.SetOnReceive(func(notif signalcli.ReceiveNotification) {
			if err := ingestor.HandleReceive(ctx, notif); err != nil {
				logger.Warn("handle receive envelope", "err", err)
			}
		})
		rpcClient.SetOnStatusChange(func(connected bool, errMsg string) {
			hub.BroadcastEphemeral("daemon.status", map[string]any{
				"connected": connected,
				"error":     errMsg,
				"account":   rpcClient.Account(),
			})
			if connected {
				go func() {
					sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
					defer cancel()
					if err := ingestor.SyncContactsAndGroups(sctx); err != nil {
						logger.Warn("initial contact/group sync failed", "err", err)
					}
				}()
			}
		})

		rpcClient.Start(ctx)
		defer rpcClient.Close()
	}

	// Background maintenance loop: prune expired sessions, stale uploads, and old event_log entries
	go func() {
		ticker := time.NewTicker(1 * time.Hour)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				now := time.Now()
				_ = st.PruneExpiredSessions(ctx, now.UnixMilli())
				cutoff := now.Add(-time.Duration(cfg.EventRetentionDays) * 24 * time.Hour).UnixMilli()
				_ = st.PruneOldEvents(ctx, cutoff)
				ms.CleanupStaged(2 * time.Hour)
			}
		}
	}()

	var rpcIface signalcli.RPC
	if rpcClient != nil {
		rpcIface = rpcClient
	}

	apiServer := api.NewServer(api.ServerDeps{
		Store:      st,
		Auth:       authMgr,
		Media:      ms,
		Hub:        hub,
		Push:       pushSvc,
		RPC:        rpcIface,
		Ingestor:   ingestor,
		Previews:   previewFetcher,
		DeviceName: cfg.SignalCLI.DeviceName,
		Logger:     logger,
	})

	httpSrv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           apiServer.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("SignalRelay listening", "addr", cfg.ListenAddr, "data_dir", cfg.DataDir)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutting down SignalRelay...")
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
		return nil
	case err := <-errCh:
		return err
	}
}

func cmdImportDesktop(args []string) error {
	fs := flag.NewFlagSet("import-desktop", flag.ExitOnError)
	cfgPath := fs.String("config", config.DefaultConfigPath(), "path to config.yaml")
	signalDir := fs.String("signal-dir", importer.DefaultSignalDesktopDir(), "path to Signal Desktop data directory")
	sqlKey := fs.String("sqlcipher-key", "", "optional 64-hex-char SQLCipher key (bypasses OS keychain unwrap)")
	dryRun := fs.Bool("dry-run", false, "inspect and count items without writing to SignalRelay DB")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}

	st, err := store.Open(cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()

	ms, err := media.NewStore(cfg.MediaDir(), cfg.StagingDir(), cfg.MaxUploadBytes)
	if err != nil {
		return err
	}

	fmt.Printf("Reading Signal Desktop data from %s (dry_run=%v)...\n", *signalDir, *dryRun)
	report, err := importer.ImportDesktop(context.Background(), st, ms, importer.Options{
		SignalDir:    *signalDir,
		DryRun:       *dryRun,
		SQLCipherKey: *sqlKey,
	})
	if err != nil {
		return err
	}

	enc, _ := json.MarshalIndent(report, "", "  ")
	fmt.Printf("Import complete:\n%s\n", string(enc))
	return nil
}

func cmdLink(args []string) error {
	fs := flag.NewFlagSet("link", flag.ExitOnError)
	cfgPath := fs.String("config", config.DefaultConfigPath(), "path to config.yaml")
	deviceName := fs.String("device-name", "", "linked device name shown in Signal Mobile")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	name := *deviceName
	if name == "" {
		name = cfg.SignalCLI.DeviceName
	}

	cmdArgs := make([]string, 0, 6)
	if cfg.SignalCLI.ConfigDir != "" {
		cmdArgs = append(cmdArgs, "--config", cfg.SignalCLI.ConfigDir)
	}
	cmdArgs = append(cmdArgs, "link", "-n", name)

	fmt.Printf("Running: %s %s\n", cfg.SignalCLI.Binary, strings.Join(cmdArgs, " "))
	fmt.Println("Scan the printed sgnl:// URI as a QR code in Signal Mobile -> Settings -> Linked Devices.")
	cmd := exec.Command(cfg.SignalCLI.Binary, cmdArgs...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	return cmd.Run()
}

type linkPreviewAdapter struct {
	f *linkpreview.Fetcher
}

func (a linkPreviewAdapter) ExtractURL(text string) string {
	return linkpreview.ExtractFirstURL(text)
}

func (a linkPreviewAdapter) Resolve(ctx context.Context, rawURL string) (signalcli.FetchedPreview, error) {
	res, err := a.f.Fetch(ctx, rawURL)
	if err != nil {
		return signalcli.FetchedPreview{}, err
	}
	return signalcli.FetchedPreview{
		URL:         res.URL,
		Title:       res.Title,
		Description: res.Description,
		SiteName:    res.SiteName,
		AuthorName:  res.AuthorName,
		OEmbedType:  res.OEmbedType,
		ImagePath:   res.ImagePath,
		ImageWidth:  res.ImageWidth,
		ImageHeight: res.ImageHeight,
	}, nil
}
