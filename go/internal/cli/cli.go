// Package cli wires the pvefleetctl commands.
package cli

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/benschwarz1982/proxmox-fleet-provisioning/go/internal/blob"
	"github.com/benschwarz1982/proxmox-fleet-provisioning/go/internal/config"
	"github.com/benschwarz1982/proxmox-fleet-provisioning/go/internal/provision"
	"github.com/benschwarz1982/proxmox-fleet-provisioning/go/internal/redfish"
	"github.com/benschwarz1982/proxmox-fleet-provisioning/go/internal/release"
)

func logf(format string, args ...any) { fmt.Fprintf(os.Stdout, format+"\n", args...) }

// Main runs the command line and returns the exit code.
func Main(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	root := &cobra.Command{
		Use:           "pvefleetctl",
		Short:         "Unattended Proxmox VE installs for HPE ProLiant servers via iLO Redfish",
		Long:          "All settings come from environment variables - see README.md.",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(provisionCommand(), releaseCommand(), versionCommand())
	root.SetArgs(args)
	if err := root.ExecuteContext(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "ERROR:", err)
		return 1
	}
	return 0
}

// metadataClient fetches SHA256SUMS: short timeout, https-only redirects.
func metadataClient() *http.Client {
	c := blob.NewHTTPClient(true)
	c.Timeout = 30 * time.Second
	return c
}

func resolver(cfg *config.Config, client *http.Client) release.Resolver {
	r := release.Resolver{BaseURL: cfg.ISOBaseURL, Major: cfg.Major, Keyring: cfg.Keyring, HTTP: client, Log: logf}
	if cfg.ISOName != "" {
		r.Pin = release.ISO{Name: cfg.ISOName, SHA256: cfg.ISOSHA256}
	}
	return r
}

func provisionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "provision",
		Short: "Reinstall one server (PVE_HOSTNAME, PVE_STATIC_IP, ILO_URL, ...)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(os.Getenv)
			if err != nil {
				return err
			}
			work, err := os.MkdirTemp("", "pvefleetctl-")
			if err != nil {
				return err
			}
			defer os.RemoveAll(work)
			client := blob.NewHTTPClient(false)
			r := &provision.Runner{
				Cfg: cfg,
				ILO: redfish.New(cfg.ILOURL, cfg.ILOUser, cfg.ILOPassword),
				Store: blob.Store{
					Endpoint:  "https://" + cfg.StorageAccount + ".blob.core.windows.net",
					Container: cfg.Container, SASToken: cfg.SASToken, HTTP: client, Log: logf,
				},
				HTTP:    blob.NewHTTPClient(true),
				Release: resolver(cfg, metadataClient()),
				WorkDir: work,
				Timing:  provision.DefaultTiming,
				Log:     logf,
				Sleep:   provision.Sleep,
				Now:     time.Now,
				Assist:  provision.Assistant,
			}
			return r.Run(cmd.Context())
		},
	}
}

func releaseCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "release",
		Short: "Print the stock ISO a run would use (name and SHA-256), e.g. to seed the Blob mirror",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.LoadRelease(os.Getenv)
			if err != nil {
				return err
			}
			r := resolver(cfg, metadataClient())
			r.Log = func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }
			iso, err := r.Resolve(cmd.Context())
			if err != nil {
				return err
			}
			fmt.Printf("%s  %s\n", iso.SHA256, iso.Name)
			return nil
		},
	}
}

func versionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Args:  cobra.NoArgs,
		Run: func(*cobra.Command, []string) {
			v := "(devel)"
			if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" {
				v = bi.Main.Version
			}
			fmt.Println("pvefleetctl", v)
		},
	}
}
