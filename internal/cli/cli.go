package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"

	"golang.org/x/term"

	"server-locker/internal/app"
	"server-locker/internal/config"
	"server-locker/internal/provider/aliyun"
	"server-locker/internal/publicip"
	"server-locker/internal/rules"
	"server-locker/internal/terminal"
	"server-locker/internal/version"
)

const usage = `server-locker 1.0.0

用法:
  server-locker                  启动并自动刷新（等价 run）
  server-locker run [flags]       前台运行
  server-locker doctor [flags]    只读体检：配置、安全组、公网 IP
  server-locker config [--config] 打印生效配置（密钥脱敏）
  server-locker version           打印版本
  server-locker help              显示帮助

run flags:
  --config <path>       使用外部配置（默认读取嵌入配置）
  --interval <duration> 开发测试用刷新间隔，最小 1m（默认 30m）
  --once                只同步一次，不进入循环（退出不清理规则）
  --no-color            禁用颜色
  --json                JSON Lines 输出（同时关闭 Bubble Tea）
  --verbose             输出更多日志到 stderr
`

func Run(args []string) int {
	if len(args) == 0 {
		return runCommand(nil)
	}
	switch args[0] {
	case "run":
		return runCommand(args[1:])
	case "doctor":
		return doctorCommand(args[1:])
	case "config":
		return configCommand(args[1:])
	case "version", "--version", "-v":
		fmt.Println(version.Version)
		return 0
	case "help", "--help", "-h":
		fmt.Print(usage)
		return 0
	default:
		if strings.HasPrefix(args[0], "-") {
			return runCommand(args)
		}
		fmt.Fprintf(os.Stderr, "未知命令 %q\n\n%s", args[0], usage)
		return 2
	}
}

func runCommand(args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configPath := fs.String("config", "", "config file path")
	interval := fs.Duration("interval", 0, "refresh interval (test only)")
	once := fs.Bool("once", false, "sync once and exit")
	noColor := fs.Bool("no-color", false, "disable color")
	jsonOut := fs.Bool("json", false, "JSON Lines output")
	verbose := fs.Bool("verbose", false, "verbose logs")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "配置错误：", err)
		return 1
	}
	if *interval > 0 {
		if *interval < time.Minute || *interval > 24*time.Hour {
			fmt.Fprintln(os.Stderr, "--interval 必须在 1m 到 24h 之间")
			return 2
		}
		cfg.RefreshMinutes = int(*interval / time.Minute)
	}
	if envNoColor() {
		*noColor = true
	}

	logger := discardLogger()
	if *verbose {
		logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}

	sigCtx, stop := signal.NotifyContext(context.Background(), exitSignals()...)
	defer stop()
	ctx, cancel := context.WithCancel(sigCtx)
	defer cancel()

	backend, err := aliyun.New(cfg.Aliyun)
	if err != nil {
		fmt.Fprintln(os.Stderr, "初始化阿里云客户端失败：", err)
		return 1
	}
	targets, err := resolveTargets(ctx, backend, cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "安全组解析失败：", err)
		return 1
	}

	device, err := app.NewDeviceName()
	if err != nil {
		fmt.Fprintln(os.Stderr, "生成设备名称失败：", err)
		return 1
	}
	controller := app.New(cfg, targets, backend, publicip.New(), device, logger)

	var cleanupOnce sync.Once
	cleanupOwn := func() {
		cleanupOnce.Do(func() {
			if *once || !controller.Applied() {
				return
			}
			// Windows gives a closed console a few seconds before terminating the
			// process, so keep the exit cleanup short.
			cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cleanupCancel()
			n, err := controller.CleanupOwn(cleanupCtx)
			if err != nil {
				fmt.Fprintln(os.Stderr, "退出清理本机规则失败：", err)
			}
			if n > 0 {
				fmt.Fprintf(os.Stderr, "已清理本机规则 %d 条\n", n)
			}
		})
	}

	if *once {
		runCtx, stopRun := context.WithCancel(ctx)
		defer stopRun()
		go drainEvents(runCtx, controller.Events(), *jsonOut, os.Stdout)
		if err := controller.RunOnce(runCtx); err != nil {
			fmt.Fprintln(os.Stderr, "同步失败：", err)
			return 1
		}
		return 0
	}

	isTTY := term.IsTerminal(int(os.Stdout.Fd())) && term.IsTerminal(int(os.Stdin.Fd()))
	if isTTY && !*jsonOut {
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := controller.Run(ctx); err != nil {
				logger.Error("controller stopped", "error", err)
			}
		}()
		uiErr := terminal.Run(ctx, controller.Events(), controller.Refresh, *noColor, cfg.RefreshDuration())
		stop()
		wg.Wait()
		cleanupOwn()
		if uiErr != nil {
			fmt.Fprintln(os.Stderr, "界面错误：", uiErr)
			return 1
		}
		return 0
	}

	go drainEvents(ctx, controller.Events(), *jsonOut, os.Stdout)
	if err := controller.Run(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "运行失败：", err)
		return 1
	}
	cleanupOwn()
	return 0
}

func doctorCommand(args []string) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configPath := fs.String("config", "", "config file path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "配置错误：", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	backend, err := aliyun.New(cfg.Aliyun)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Printf("配置来源: %s\n", cfg.Source)
	fmt.Printf("端口: %v\n", cfg.Ports)
	device, err := app.NewDeviceName()
	if err != nil {
		fmt.Fprintln(os.Stderr, "生成设备名称失败：", err)
		return 1
	}
	fmt.Printf("设备名称: %s\n", device)
	targets, err := resolveTargets(ctx, backend, cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "安全组解析失败：", err)
		return 1
	}
	for _, target := range targets {
		fmt.Printf("安全组: %s/%s (%s)\n", target.RegionID, target.DisplayName(), target.GroupID)
	}
	ip, err := publicip.New().Fetch(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "公网 IP 获取失败：", err)
		return 1
	}
	fmt.Printf("公网 IP: %s\n", ip)
	now := time.Now()
	for _, target := range targets {
		items, err := backend.ListIngress(ctx, target)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: 查询失败: %v\n", target.DisplayName(), err)
			return 1
		}
		managed, own, expired := 0, 0, 0
		for _, r := range items {
			if !r.IsManaged() {
				continue
			}
			managed++
			if m, ok := rules.ParseManaged(r.Description); ok && strings.EqualFold(m.Device, device) {
				own++
			}
			if r.Expired(now) {
				expired++
			}
		}
		fmt.Printf("%s: 入方向规则 %d 条，受管 %d 条（本机 %d 条，超过 12 小时 %d 条）\n",
			target.DisplayName(), len(items), managed, own, expired)
	}
	return 0
}

func configCommand(args []string) int {
	fs := flag.NewFlagSet("config", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configPath := fs.String("config", "", "config file path")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "配置错误：", err)
		return 1
	}
	out, _ := json.MarshalIndent(cfg.Masked(), "", "  ")
	fmt.Println(string(out))
	return 0
}

func resolveTargets(ctx context.Context, client *aliyun.Client, cfg *config.Config) ([]rules.Target, error) {
	out := make([]rules.Target, 0, len(cfg.Aliyun.Targets))
	for i, t := range cfg.Aliyun.Targets {
		target, err := client.Resolve(ctx, t)
		if err != nil {
			return nil, fmt.Errorf("targets[%d]: %w", i, err)
		}
		out = append(out, target)
	}
	return out, nil
}

func drainEvents(ctx context.Context, events <-chan app.Event, jsonOut bool, out io.Writer) {
	enc := json.NewEncoder(out)
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			if jsonOut {
				record := map[string]any{
					"time": time.Now().Format(time.RFC3339),
				}
				if ev.Kind == app.EventLog {
					record["kind"] = "log"
					record["text"] = ev.Text
				} else {
					record["kind"] = "state"
					record["state"] = ev.State
				}
				_ = enc.Encode(record)
				continue
			}
			if ev.Kind == app.EventLog {
				fmt.Fprintf(out, "[%s] %s\n", time.Now().Format("15:04:05"), ev.Text)
			}
		}
	}
}

func envNoColor() bool {
	_, ok := os.LookupEnv("NO_COLOR")
	return ok
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
