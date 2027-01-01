package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	accountspage "coding-plan-usage/internal/accounts"
	"coding-plan-usage/internal/app"
	"coding-plan-usage/internal/chatgpt"
	"coding-plan-usage/internal/collector"
	"coding-plan-usage/internal/config"
	"coding-plan-usage/internal/database"
	"coding-plan-usage/internal/feishu"
	"coding-plan-usage/internal/notify"
	"coding-plan-usage/internal/report"
	"coding-plan-usage/internal/state"
	statuspage "coding-plan-usage/internal/status"
	usagepage "coding-plan-usage/internal/usage"
	"coding-plan-usage/internal/volc"
	"coding-plan-usage/internal/wecom"
	"coding-plan-usage/internal/zhipu"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(arguments []string) int {
	if len(arguments) == 0 {
		printUsage(os.Stderr)
		return 2
	}

	switch arguments[0] {
	case "run":
		return runDaemon(arguments[1:])
	case "once":
		return runOnce(arguments[1:])
	case "validate":
		return runValidate(arguments[1:])
	case "help", "-h", "--help":
		printUsage(os.Stdout)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "未知命令 %q\n\n", arguments[0])
		printUsage(os.Stderr)
		return 2
	}
}

func runDaemon(arguments []string) int {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	configPath := flags.String("config", "config.yaml", "YAML 配置文件路径")
	if err := flags.Parse(arguments); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "run 不接受位置参数")
		return 2
	}

	runtime, err := buildRuntime(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "启动失败：%v\n", err)
		return 1
	}
	defer runtime.close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	botHandler, botServer, err := runtime.newWeComBotServer()
	if err != nil {
		fmt.Fprintf(os.Stderr, "启动失败：%v\n", err)
		return 1
	}
	runtime.logger.Info(
		"监控服务已启动",
		"poll_interval", runtime.config.PollInterval,
		"daily_at", strings.Join(runtime.config.Schedule.DailyAt, ","),
		"timezone", runtime.config.Schedule.Timezone,
		"wecom_bot", botServer != nil,
	)

	runnerDone := make(chan error, 1)
	go func() {
		runnerDone <- runtime.runner.Run(ctx, runtime.config.PollInterval)
	}()
	var botServerDone chan error
	if botServer != nil {
		botServerDone = make(chan error, 1)
		runtime.logger.Info("企业微信智能机器人回调服务已启动", "listen_address", botServer.Addr, "callback_path", wecom.BotCallbackPath, "status_path", statuspage.Path, "usage_path", usagepage.Path, "accounts_path", accountspage.Path)
		go func() {
			err := botServer.ListenAndServe()
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			}
			botServerDone <- err
		}()
	}

	var serviceErr error
	runnerFinished := false
	botServerFinished := false
	if botServerDone == nil {
		select {
		case <-ctx.Done():
		case err := <-runnerDone:
			runnerFinished = true
			if ctx.Err() == nil {
				serviceErr = err
				if serviceErr == nil {
					serviceErr = errors.New("监控调度意外停止")
				}
			}
		}
	} else {
		select {
		case <-ctx.Done():
		case err := <-runnerDone:
			runnerFinished = true
			if ctx.Err() == nil {
				serviceErr = err
				if serviceErr == nil {
					serviceErr = errors.New("监控调度意外停止")
				}
			}
		case err := <-botServerDone:
			botServerFinished = true
			if ctx.Err() == nil {
				serviceErr = err
				if serviceErr == nil {
					serviceErr = errors.New("企业微信智能机器人回调服务意外停止")
				}
			}
		}
	}
	stop()

	shutdownContext, cancelShutdown := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelShutdown()
	if botServer != nil {
		if err := botServer.Shutdown(shutdownContext); err != nil && serviceErr == nil {
			serviceErr = fmt.Errorf("停止企业微信智能机器人回调服务: %w", err)
		}
		if err := botHandler.Close(shutdownContext); err != nil && serviceErr == nil {
			serviceErr = err
		}
		if !botServerFinished {
			if err := <-botServerDone; err != nil && serviceErr == nil {
				serviceErr = err
			}
		}
	}
	if !runnerFinished {
		if err := <-runnerDone; err != nil && serviceErr == nil {
			serviceErr = err
		}
	}
	if serviceErr != nil {
		fmt.Fprintf(os.Stderr, "服务异常退出：%v\n", serviceErr)
		return 1
	}
	runtime.logger.Info("监控服务已停止")
	return 0
}

func runOnce(arguments []string) int {
	flags := flag.NewFlagSet("once", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	configPath := flags.String("config", "config.yaml", "YAML 配置文件路径")
	dryRun := flags.Bool("dry-run", false, "只查询并预览，不调用 webhook、不写状态")
	verbose := flags.Bool("verbose", false, "预览详情视图：每个窗口都显示重置剩余时间，需与 --dry-run 同时使用")
	if err := flags.Parse(arguments); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "once 不接受位置参数")
		return 2
	}
	mode, err := onceMode(*dryRun, *verbose)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}

	runtime, err := buildRuntime(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "启动失败：%v\n", err)
		return 1
	}
	defer runtime.close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	outcome, err := runtime.runner.Execute(ctx, mode)
	if err != nil {
		fmt.Fprintf(os.Stderr, "执行失败：%v\n", err)
		return 1
	}
	if *dryRun {
		fmt.Println(strings.Join(outcome.Messages, "\n\n--- 下一条通知消息 ---\n\n"))
	} else {
		fmt.Fprintf(os.Stderr, "推送成功：账号 %d 个，失败 %d 个，消息 %d 条\n", outcome.Successful, outcome.Failed, len(outcome.Messages))
	}
	if outcome.Failed > 0 {
		return 1
	}
	return 0
}

// onceMode rejects --verbose on its own so that it never silently triggers a
// push: the detailed report is only available as a preview.
func onceMode(dryRun, verbose bool) (app.ExecuteMode, error) {
	switch {
	case dryRun && verbose:
		return app.ModeDryRunVerbose, nil
	case dryRun:
		return app.ModeDryRun, nil
	case verbose:
		return "", errors.New("--verbose 只能与 --dry-run 同时使用")
	default:
		return app.ModeOnce, nil
	}
}

func runValidate(arguments []string) int {
	flags := flag.NewFlagSet("validate", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	configPath := flags.String("config", "config.yaml", "YAML 配置文件路径")
	if err := flags.Parse(arguments); err != nil {
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "validate 不接受位置参数")
		return 2
	}
	result, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "配置无效：%v\n", err)
		return 1
	}
	printWarnings(result.Warnings)
	fmt.Printf("配置有效：%d 个账号，轮询间隔 %s，每日推送 %s %s\n", len(result.Config.Accounts), result.Config.PollInterval, result.Config.Schedule.Timezone, strings.Join(result.Config.Schedule.DailyAt, ", "))
	return 0
}

type applicationRuntime struct {
	config   config.Config
	runner   *app.Runner
	details  accountspage.Query
	invoicer accountspage.Invoicer
	database *database.DB
	// chatGPT 为空表示没有配置 chatgpt.encryption_key。
	chatGPT *chatgpt.Manager
	status  *statuspage.Counter
	logger  *slog.Logger
}

func (runtime *applicationRuntime) close() {
	if err := runtime.database.Close(); err != nil {
		runtime.logger.Warn("关闭数据库失败", "error", err)
	}
}

// openChatGPT returns nil when ChatGPT is not configured.
func openChatGPT(ctx context.Context, cfg config.Config, db *database.DB, logger *slog.Logger) (*chatgpt.Manager, error) {
	if !cfg.ChatGPT.Enabled() {
		return nil, nil
	}
	names := make([]string, len(cfg.Accounts))
	for index, account := range cfg.Accounts {
		names[index] = account.Name
	}
	authorized, err := db.ChatGPTAccounts(ctx)
	if err != nil {
		return nil, err
	}
	for _, account := range authorized {
		if slices.Contains(names, account.Name) {
			return nil, fmt.Errorf("配置文件里的账号名称 %q 与已授权的 ChatGPT 账号重复，请修改配置", account.Name)
		}
	}
	if proxy := cfg.ChatGPT.Proxy; proxy != nil {
		logger.Info("ChatGPT 请求使用代理", "scheme", proxy.Scheme, "address", proxy.Host)
	}
	return chatgpt.NewManager(chatgpt.NewClient(cfg.ChatGPT.Proxy), db, names, logger), nil
}

func buildRuntime(configPath string) (*applicationRuntime, error) {
	result, err := config.Load(configPath)
	if err != nil {
		return nil, err
	}
	printWarnings(result.Warnings)
	cfg := result.Config
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	db, err := database.Open(context.Background(), cfg.Database.File, cfg.ChatGPT.Key)
	if err != nil {
		return nil, err
	}
	built := false
	defer func() {
		if !built {
			_ = db.Close()
		}
	}()
	chatGPT, err := openChatGPT(context.Background(), cfg, db, logger)
	if err != nil {
		return nil, err
	}

	volcClient := volc.NewClient()
	zhipuClient := zhipu.NewClient()
	collectorOptions := []collector.Option{collector.WithZhipuClient(zhipuClient)}
	if chatGPT != nil {
		collectorOptions = append(collectorOptions, collector.WithChatGPTClient(chatGPT))
	}
	usageCollector := collector.New(cfg.Accounts, volcClient, collectorOptions...)
	renderer := report.NewRenderer(cfg.Location, cfg.Alert.ThresholdPercent)
	targets := make([]notify.Target, 0, 2)
	if cfg.WeCom.WebhookURL != "" {
		targets = append(targets, notify.Target{Name: "企业微信", Sender: wecom.New(cfg.WeCom.WebhookURL)})
	}
	if cfg.Feishu.WebhookURL != "" {
		targets = append(targets, notify.Target{Name: "飞书", Sender: feishu.New(cfg.Feishu.WebhookURL, cfg.Feishu.Secret)})
	}
	sender := notify.New(targets...)
	store := state.NewStore(cfg.State.File)
	statusCounter := statuspage.New(cfg.Location, time.Now)
	dailyTimes := make([]app.DailyTime, len(cfg.DailyTimes))
	for index, dailyTime := range cfg.DailyTimes {
		dailyTimes[index] = app.DailyTime{Hour: dailyTime.Hour, Minute: dailyTime.Minute}
	}
	runner, err := app.NewRunner(app.RunnerConfig{
		Location:   cfg.Location,
		Threshold:  cfg.Alert.ThresholdPercent,
		DailyTimes: dailyTimes,
		Stats:      statusCounter,
		History:    db,
	}, usageCollector, sender, renderer, store, logger, time.Now)
	if err != nil {
		return nil, err
	}
	built = true
	return &applicationRuntime{
		config:   cfg,
		runner:   runner,
		details:  usageCollector.CollectDetails,
		invoicer: usageCollector,
		database: db,
		chatGPT:  chatGPT,
		status:   statusCounter,
		logger:   logger,
	}, nil
}

func (runtime *applicationRuntime) newWeComBotServer() (*wecom.BotHandler, *http.Server, error) {
	bot := runtime.config.WeCom.Bot
	if !bot.Enabled() {
		return nil, nil, nil
	}
	query := func(ctx context.Context, verbose bool) (string, error) {
		runtime.status.RecordActiveQuery()
		mode := app.ModeDryRun
		if verbose {
			mode = app.ModeDryRunVerbose
		}
		outcome, err := runtime.runner.Execute(ctx, mode)
		if err != nil {
			return "", err
		}
		return strings.Join(outcome.Messages, "\n\n---\n\n"), nil
	}
	usageHandler, err := usagepage.NewHandler(query, runtime.logger)
	if err != nil {
		return nil, nil, err
	}
	var accountsOptions []accountspage.Option
	if runtime.chatGPT != nil {
		accountsOptions = append(accountsOptions, accountspage.WithChatGPT(runtime.chatGPT))
	}
	accountsHandler, err := accountspage.NewHandler(runtime.details, runtime.invoicer, runtime.config.Location, runtime.logger, nil, accountsOptions...)
	if err != nil {
		return nil, nil, err
	}
	botQuery := func(ctx context.Context) (string, error) {
		return query(ctx, false)
	}
	handler, err := wecom.NewBotHandler(bot.Token, bot.EncodingAESKey, botQuery, nil, runtime.logger)
	if err != nil {
		return nil, nil, err
	}
	mux := http.NewServeMux()
	mux.Handle(wecom.BotCallbackPath, handler)
	mux.Handle(statuspage.Path, runtime.status)
	mux.Handle(usagepage.Path, usageHandler)
	mux.Handle(accountspage.Path, accountsHandler)
	mux.Handle(accountspage.InvoicePath, accountsHandler)
	mux.Handle(accountspage.ChatGPTPath, accountsHandler)
	server := &http.Server{
		Addr:              bot.ListenAddress,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      35 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	return handler, server, nil
}

func printWarnings(warnings []string) {
	for _, warning := range warnings {
		fmt.Fprintf(os.Stderr, "警告：%s\n", warning)
	}
}

func printUsage(output *os.File) {
	fmt.Fprintln(output, "Coding Plan 用量监控")
	fmt.Fprintln(output)
	fmt.Fprintln(output, "用法：")
	fmt.Fprintln(output, "  coding-plan-usage run      --config config.yaml")
	fmt.Fprintln(output, "  coding-plan-usage once     --config config.yaml [--dry-run [--verbose]]")
	fmt.Fprintln(output, "  coding-plan-usage validate --config config.yaml")
}
