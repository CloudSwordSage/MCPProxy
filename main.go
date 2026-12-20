package main

import (
	"embed"
	"log"
	"os"

	"mcpproxy/internal/app"
	"mcpproxy/internal/shell"
)

// Wails embeds the built frontend assets into the executable.
//
//go:embed all:frontend/dist
var assets embed.FS

//go:embed build/appicon.png
var trayIcon []byte

func main() {
	err := shell.Run(shell.RunOptions{
		Args:     os.Args[1:],
		Assets:   assets,
		TrayIcon: trayIcon,
		Version:  app.DefaultAppVersion,
	})
	if err != nil {
		log.Fatal(err)
	}
}
