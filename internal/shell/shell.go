package shell

import (
	"context"
	"fmt"
	"io/fs"
	"log"
	"log/slog"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"mcpproxy/internal/app"
	"mcpproxy/internal/telemetry"
)

const (
	appUniqueID    = "com.mcpproxy.app"
	autostartID    = "com.mcpproxy.app"
	appDisplayName = "MCPProxy"
)

// RunOptions carries entry-point assets and arguments into the desktop shell.
type RunOptions struct {
	Args     []string
	Assets   fs.FS
	TrayIcon []byte
	Version  string
	// Logger receives Wails framework logs; nil keeps Wails' default logger.
	Logger *slog.Logger
	// NewApp overrides application.New for tests; nil uses the real Wails app.
	NewApp func(application.Options) *application.App
}

// Shell is COMP-7: it owns the Wails application, window, tray, autostart and
// bridges engine events to the Web UI.
type Shell struct {
	args   Args
	engine *app.Engine

	app    *application.App
	window *application.WebviewWindow
	tray   *application.SystemTray

	quitting     atomic.Bool
	shutdownOnce sync.Once

	trayTrigger chan struct{}
	trayMu      sync.Mutex
}

var _ telemetry.Emitter = (*Shell)(nil)

// Run starts the desktop application. It blocks until the application exits.
func Run(opts RunOptions) error {
	args, err := ParseArgs(opts.Args)
	if err != nil {
		return err
	}
	shell := &Shell{args: args, trayTrigger: make(chan struct{}, 1)}
	log.Printf("desktop shell starting configPath=%q hidden=%v", args.ConfigPath, args.Hidden)
	service := &AppService{shell: shell}
	newApp := opts.NewApp
	if newApp == nil {
		newApp = application.New
	}
	wailsApp := newApp(application.Options{
		Name:        appDisplayName,
		Description: "Local MCP proxy desktop application",
		Logger:      opts.Logger,
		ErrorHandler: func(err error) {
			log.Printf("[wails-error] %v\n%s", err, debug.Stack())
		},
		Services: []application.Service{
			application.NewService(service),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(opts.Assets),
		},
		SingleInstance: &application.SingleInstanceOptions{
			UniqueID: appUniqueID,
			OnSecondInstanceLaunch: func(application.SecondInstanceData) {
				log.Printf("second instance launch received; showing existing window")
				shell.showWindow()
			},
		},
		OnShutdown: func() { shell.shutdown() },
		Windows: application.WindowsOptions{
			DisableQuitOnLastWindowClosed: true,
		},
		Linux: application.LinuxOptions{
			DisableQuitOnLastWindowClosed: true,
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: false,
		},
	})
	shell.app = wailsApp
	log.Printf("wails application initialized")

	engine, err := app.NewEngine(app.Options{
		ConfigPath:    args.ConfigPath,
		Emitter:       shell,
		ClientVersion: opts.Version,
	})
	if err != nil {
		return err
	}
	shell.engine = engine
	if startErr := engine.Start(context.Background()); startErr != nil {
		log.Printf("MCPProxy started with configuration error: %v", startErr)
	}
	snapshot := engine.Snapshot()
	log.Printf("engine started port=%d listening=%v listenError=%q configError=%q servers=%d",
		snapshot.Listen.Port, snapshot.Listen.Listening, snapshot.Listen.Error, snapshot.ConfigError, len(snapshot.Instances))
	shell.createWindow()
	shell.createTray(opts.TrayIcon)
	go shell.trayWorker()
	if err := wailsApp.Run(); err != nil {
		log.Printf("wails event loop exited with error: %v", err)
		shell.shutdown()
		return err
	}
	log.Printf("wails event loop exited normally")
	shell.shutdown()
	return nil
}

func (s *Shell) createWindow() {
	window := s.app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:             "main",
		Title:            appDisplayName,
		Width:            1200,
		Height:           780,
		MinWidth:         960,
		MinHeight:        640,
		BackgroundColour: application.NewRGB(16, 18, 24),
		Hidden:           s.args.Hidden,
		URL:              "/",
	})
	window.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
		if s.quitting.Load() {
			return
		}
		log.Printf("main window close requested; hiding to tray")
		event.Cancel()
		window.Hide()
	})
	s.window = window
}

func (s *Shell) createTray(icon []byte) {
	tray := s.app.SystemTray.New()
	if len(icon) > 0 {
		tray.SetIcon(icon)
	}
	tray.SetTooltip(appDisplayName)
	tray.OnClick(func() { s.showWindow() })
	tray.OnRightClick(func() {
		if s.tray != nil {
			s.tray.OpenMenu()
		}
	})
	s.tray = tray
	s.rebuildTrayMenu()
}

func (s *Shell) showWindow() {
	if s.window == nil {
		return
	}
	s.window.Show()
	s.window.UnMinimise()
	s.window.Focus()
}

func (s *Shell) quit() {
	if s.quitting.CompareAndSwap(false, true) {
		log.Printf("quit requested; stopping application")
		if s.app != nil {
			s.app.Quit()
		}
	}
}

func (s *Shell) shutdown() {
	s.shutdownOnce.Do(func() {
		log.Printf("application shutdown starting")
		if s.engine != nil {
			if err := s.engine.Shutdown(context.Background()); err != nil {
				log.Printf("engine shutdown error: %v", err)
			}
		}
		log.Printf("application shutdown complete")
	})
}

// Emit bridges core events to Wails events and refreshes the tray menu.
func (s *Shell) Emit(name string, payload any) {
	if s.app != nil {
		s.app.Event.Emit(name, payload)
	}
	switch name {
	case eventInstanceState, eventConfigApplied, eventAppError:
		s.triggerTrayRefresh()
	}
}

func (s *Shell) triggerTrayRefresh() {
	if s.trayTrigger == nil {
		return
	}
	select {
	case s.trayTrigger <- struct{}{}:
	default:
	}
}

func (s *Shell) trayWorker() {
	for range s.trayTrigger {
		time.Sleep(20 * time.Millisecond)
		s.rebuildTrayMenu()
	}
}

func (s *Shell) rebuildTrayMenu() {
	if s.app == nil || s.tray == nil || s.engine == nil {
		return
	}
	s.trayMu.Lock()
	defer s.trayMu.Unlock()
	snapshot := s.engine.Snapshot()
	menu := s.app.NewMenu()
	openItem := menu.Add("打开主界面")
	openItem.OnClick(func(*application.Context) { s.showWindow() })
	menu.AddSeparator()
	if len(snapshot.Instances) == 0 {
		empty := menu.Add("暂无已配置服务器")
		empty.SetEnabled(false)
	}
	for _, instance := range snapshot.Instances {
		state := stateLabel(instance.State)
		name := instance.Name
		submenu := menu.AddSubmenu(fmt.Sprintf("%s（%s）", name, state))
		statusItem := submenu.Add("状态：" + state)
		statusItem.SetEnabled(false)
		startItem := submenu.Add("启动")
		startItem.SetEnabled(instance.State != telemetry.StateDisabled && instance.State != telemetry.StateRunning && instance.State != telemetry.StateStarting)
		startItem.OnClick(func(*application.Context) { s.runServerAction("start", name) })
		stopItem := submenu.Add("停止")
		stopItem.SetEnabled(instance.State == telemetry.StateRunning || instance.State == telemetry.StateStarting || instance.State == telemetry.StateRestarting)
		stopItem.OnClick(func(*application.Context) { s.runServerAction("stop", name) })
		restartItem := submenu.Add("重启")
		restartItem.SetEnabled(instance.State != telemetry.StateDisabled)
		restartItem.OnClick(func(*application.Context) { s.runServerAction("restart", name) })
	}
	menu.AddSeparator()
	enabled, _ := s.autostartStatus()
	autostartItem := menu.AddCheckbox("开机自启", enabled)
	autostartItem.OnClick(func(ctx *application.Context) {
		checked := false
		if item := ctx.ClickedMenuItem(); item != nil {
			checked = item.Checked()
		}
		if err := s.setAutostart(checked); err != nil {
			log.Printf("failed to change autostart: %v", err)
		}
		s.triggerTrayRefresh()
	})
	menu.AddSeparator()
	quitItem := menu.Add("退出")
	quitItem.OnClick(func(*application.Context) { s.quit() })
	s.tray.SetMenu(menu)
}

func (s *Shell) runServerAction(action, name string) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var err error
		switch action {
		case "start":
			err = s.engine.StartServer(ctx, name)
		case "stop":
			err = s.engine.StopServer(ctx, name)
		case "restart":
			err = s.engine.RestartServer(ctx, name)
		}
		if err != nil {
			log.Printf("server %s %s failed: %v", name, action, err)
		}
		s.triggerTrayRefresh()
	}()
}

func stateLabel(state telemetry.InstanceState) string {
	switch state {
	case telemetry.StateDisabled:
		return "已禁用"
	case telemetry.StateStopped:
		return "已停止"
	case telemetry.StateStarting:
		return "启动中"
	case telemetry.StateRunning:
		return "运行中"
	case telemetry.StateRestarting:
		return "重启中"
	case telemetry.StateStopping:
		return "停止中"
	default:
		return string(state)
	}
}

func (s *Shell) autostartStatus() (bool, error) {
	if s.app == nil || s.app.Autostart == nil {
		return false, fmt.Errorf("desktop autostart manager is unavailable")
	}
	return s.app.Autostart.IsEnabled()
}

func (s *Shell) setAutostart(enabled bool) error {
	if s.app == nil || s.app.Autostart == nil {
		return fmt.Errorf("desktop autostart manager is unavailable")
	}
	if !enabled {
		return s.app.Autostart.Disable()
	}
	return s.app.Autostart.EnableWithOptions(application.AutostartOptions{
		Identifier: autostartID,
		Arguments:  s.autostartArguments(),
	})
}

func (s *Shell) autostartArguments() []string {
	args := []string{"--hidden"}
	if s.args.HasConfigArg && s.args.ConfigPath != "" {
		args = append(args, "--config", s.args.ConfigPath)
	}
	return args
}
