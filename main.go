package main

import (
	"embed"
	"log"
	"log/slog"
	"os"

	"mcpproxy/internal/app"
	"mcpproxy/internal/diag"
	"mcpproxy/internal/shell"
)

// Wails embeds the built frontend assets into the executable.
//
//go:embed all:frontend/dist
var assets embed.FS

//go:embed build/appicon.png
var trayIcon []byte

func main() {
	var logger *slog.Logger
	if diagLog, err := diag.OpenDefault(); err == nil {
		defer diagLog.Close()
		if installErr := diag.Install(diagLog); installErr != nil {
			log.Printf("diagnostics stderr redirection failed: %v", installErr)
		}
		log.Printf("MCPProxy process starting pid=%d version=%s args=%q", os.Getpid(), app.DefaultAppVersion, os.Args[1:])
		logger = slog.New(slog.NewTextHandler(diagLog, &slog.HandlerOptions{Level: slog.LevelInfo}))
	} else {
		log.Printf("diagnostics log unavailable: %v", err)
	}
	err := shell.Run(shell.RunOptions{
		Args:     os.Args[1:],
		Assets:   assets,
		TrayIcon: trayIcon,
		Version:  app.DefaultAppVersion,
		Logger:   logger,
	})
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("MCPProxy process stopped normally")
}
