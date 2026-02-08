//go:build desktop

package main

import (
	"fmt"
	"os"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

func runConsoleApp(app *App) error {
	if app == nil {
		return fmt.Errorf("console app is required")
	}

	return wails.Run(&options.App{
		Title:         "Remote Controller",
		Width:         1320,
		Height:        860,
		DisableResize: false,
		AssetServer:   &assetserver.Options{Assets: os.DirFS("frontend/dist")},
		OnStartup:     app.startup,
		Bind:          []any{app},
	})
}
