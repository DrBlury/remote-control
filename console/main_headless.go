//go:build !desktop

package main

import "fmt"

func runConsoleApp(app *App) error {
	if app == nil {
		return fmt.Errorf("console app is required")
	}
	return nil
}
