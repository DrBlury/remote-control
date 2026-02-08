package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/drblury/remote-controller/builder"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}

	subcommand := os.Args[1]
	switch subcommand {
	case "init":
		if err := runInit(os.Args[2:]); err != nil {
			fatal(err)
		}
	case "render":
		if err := runRender(os.Args[2:]); err != nil {
			fatal(err)
		}
	case "build-agent":
		if err := runBuildAgent(os.Args[2:]); err != nil {
			fatal(err)
		}
	case "build-remote-host":
		if err := runBuildRemoteHost(os.Args[2:]); err != nil {
			fatal(err)
		}
	case "build-all":
		if err := runBuildAll(os.Args[2:]); err != nil {
			fatal(err)
		}
	default:
		usage()
		os.Exit(1)
	}
}

func runInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	output := fs.String("output", "builder/profile.json", "path to write profile JSON")
	_ = fs.Parse(args)

	profile := builder.DefaultProfile()
	if err := builder.SaveProfile(*output, profile); err != nil {
		return err
	}
	fmt.Printf("wrote default profile: %s\n", *output)
	return nil
}

func runRender(args []string) error {
	fs := flag.NewFlagSet("render", flag.ExitOnError)
	profilePath := fs.String("profile", "builder/profile.json", "profile JSON path")
	outDir := fs.String("out", "build/default/artifacts", "artifact output directory")
	_ = fs.Parse(args)

	profile, err := builder.LoadProfile(*profilePath)
	if err != nil {
		return err
	}
	artifacts := builder.RenderArtifacts(profile)
	if err := builder.WriteArtifacts(*outDir, artifacts); err != nil {
		return err
	}
	fmt.Printf("rendered artifacts to %s\n", *outDir)
	return nil
}

func runBuildAgent(args []string) error {
	fs := flag.NewFlagSet("build-agent", flag.ExitOnError)
	profilePath := fs.String("profile", "builder/profile.json", "profile JSON path")
	repoRoot := fs.String("repo-root", ".", "repository root")
	output := fs.String("output", "", "custom output path (optional)")
	_ = fs.Parse(args)

	profile, err := builder.LoadProfile(*profilePath)
	if err != nil {
		return err
	}

	target := *output
	if target == "" {
		target = filepath.Join(profile.Build.OutputDir, "bin", builder.BinaryName("remote-controller-agent", profile.Build.GOOS))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err := builder.BuildAgentBinary(ctx, *repoRoot, profile, target); err != nil {
		return err
	}
	fmt.Printf("built custom agent binary: %s\n", target)
	return nil
}

func runBuildRemoteHost(args []string) error {
	fs := flag.NewFlagSet("build-remote-host", flag.ExitOnError)
	profilePath := fs.String("profile", "builder/profile.json", "profile JSON path")
	repoRoot := fs.String("repo-root", ".", "repository root")
	output := fs.String("output", "", "custom output path (optional)")
	_ = fs.Parse(args)

	profile, err := builder.LoadProfile(*profilePath)
	if err != nil {
		return err
	}

	target := *output
	if target == "" {
		target = filepath.Join(profile.Build.OutputDir, "bin", builder.BinaryName("control-plane", profile.Build.GOOS))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err := builder.BuildRemoteHostBinary(ctx, *repoRoot, profile, target); err != nil {
		return err
	}
	fmt.Printf("built custom remote-host binary: %s\n", target)
	return nil
}

func runBuildAll(args []string) error {
	fs := flag.NewFlagSet("build-all", flag.ExitOnError)
	profilePath := fs.String("profile", "builder/profile.json", "profile JSON path")
	repoRoot := fs.String("repo-root", ".", "repository root")
	_ = fs.Parse(args)

	profile, err := builder.LoadProfile(*profilePath)
	if err != nil {
		return err
	}

	artifactsDir := filepath.Join(profile.Build.OutputDir, "artifacts")
	if err := builder.WriteArtifacts(artifactsDir, builder.RenderArtifacts(profile)); err != nil {
		return err
	}
	fmt.Printf("rendered artifacts to %s\n", artifactsDir)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	agentOut := filepath.Join(profile.Build.OutputDir, "bin", builder.BinaryName("remote-controller-agent", profile.Build.GOOS))
	if err := builder.BuildAgentBinary(ctx, *repoRoot, profile, agentOut); err != nil {
		return err
	}
	fmt.Printf("built custom agent binary: %s\n", agentOut)

	remoteOut := filepath.Join(profile.Build.OutputDir, "bin", builder.BinaryName("control-plane", profile.Build.GOOS))
	if err := builder.BuildRemoteHostBinary(ctx, *repoRoot, profile, remoteOut); err != nil {
		return err
	}
	fmt.Printf("built custom remote-host binary: %s\n", remoteOut)
	return nil
}

func usage() {
	fmt.Print(`remote-controller builder

Usage:
  go run ./builder/cmd/builder <command> [flags]

Commands:
  init              Create a default profile JSON.
  render            Render agent + remote-host config artifacts.
  build-agent       Build a customized agent binary.
  build-remote-host Build a customized control-plane (remote-host) binary.
  build-all         Render artifacts and build both binaries.
`)
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "error: %v\n", err)
	os.Exit(1)
}
