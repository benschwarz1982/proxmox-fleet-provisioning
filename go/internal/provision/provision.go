// Package provision runs one unattended Proxmox VE installation: it builds
// (or reuses) a per-host auto-install ISO, mounts it through iLO virtual
// media and power-cycles the server.
package provision

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/modul-i-ch-190/proxmox-fleet-provisioning/go/internal/answer"
	"github.com/modul-i-ch-190/proxmox-fleet-provisioning/go/internal/blob"
	"github.com/modul-i-ch-190/proxmox-fleet-provisioning/go/internal/config"
	"github.com/modul-i-ch-190/proxmox-fleet-provisioning/go/internal/cryptpw"
	"github.com/modul-i-ch-190/proxmox-fleet-provisioning/go/internal/redfish"
	"github.com/modul-i-ch-190/proxmox-fleet-provisioning/go/internal/release"
)

// Model is the only hardware this tool provisions.
const Model = "ProLiant DL160 Gen10"

var errRemoteConsole = errors.New("an iLO Remote Console holds the virtual CD/DVD drive - disconnect it there " +
	"(Virtual Drives), close the console, or reset iLO, then run again")

// Timing of the boot override handling. The installer reboots into the
// new system partway through, and a Continuous override applies to every
// boot - so it is cleared after ClearAfter (past even a slow virtual-media
// boot, long before the install finishes) and retried every RetryEvery
// until ClearDeadline after the reset, because iLO refuses the change
// while the host is in POST.
type Timing struct {
	ClearAfter    time.Duration
	ClearDeadline time.Duration
	RetryEvery    time.Duration
	MediaPolls    int
	AbortAttempts int
}

// DefaultTiming is what real servers need.
var DefaultTiming = Timing{
	ClearAfter:    5 * time.Minute,
	ClearDeadline: 15 * time.Minute,
	RetryEvery:    10 * time.Second,
	MediaPolls:    6,
	AbortAttempts: 6,
}

// Runner holds a run's dependencies.
type Runner struct {
	Cfg      *config.Config
	ILO      *redfish.Client
	Store    blob.Store
	HTTP     *http.Client // stock ISO downloads
	Release  release.Resolver
	WorkDir  string
	Timing   Timing
	Log      func(format string, args ...any)
	Sleep    func(ctx context.Context, d time.Duration) error
	Now      func() time.Time
	Assist   func(ctx context.Context, dir string, args ...string) error
	stockISO release.ISO
}

// Assistant runs proxmox-auto-install-assistant in dir.
func Assistant(ctx context.Context, dir string, args ...string) error {
	cmd := exec.CommandContext(ctx, "proxmox-auto-install-assistant", args...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("proxmox-auto-install-assistant %s: %w", args[0], err)
	}
	return nil
}

// Sleep waits for d or until ctx is done.
func Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (r *Runner) step(format string, args ...any) {
	r.Log("=== [%s] %s ===", r.Cfg.Hostname, fmt.Sprintf(format, args...))
}

// Run provisions the server. Everything that can fail without touching
// the server (release lookup, ISO build) happens before the boot override
// is set; any error after that clears the override again.
func (r *Runner) Run(ctx context.Context) error {
	c := r.Cfg

	r.step("Resolving the stock Proxmox VE release")
	iso, err := r.Release.Resolve(ctx)
	if err != nil {
		return err
	}
	r.stockISO = iso

	r.step("Verifying the hardware model")
	sys, err := r.system(ctx)
	if err != nil {
		return err
	}
	if sys.Model != Model {
		return fmt.Errorf("unexpected model %q - refusing to provision", sys.Model)
	}
	r.Log("Model OK: %s", sys.Model)

	r.step("Discovering the NIC MAC (EthernetInterfaces/%d)", c.NICIndex)
	var nic redfish.EthernetInterface
	if err := r.ILO.Get(ctx, redfish.NIC(c.NICIndex), &nic); err != nil {
		return err
	}
	if nic.MACAddress == "" {
		return fmt.Errorf("EthernetInterfaces/%d has no MAC address", c.NICIndex)
	}
	macFilter := "*" + strings.ReplaceAll(nic.MACAddress, ":", "")
	r.Log("NIC MAC: %s -> filter %s", nic.MACAddress, macFilter)

	// Checked before anything is downloaded or changed: a Remote Console
	// that holds the virtual CD makes InsertMedia fail, and Redfish cannot
	// release it.
	var cd redfish.VirtualMedia
	if err := r.ILO.Get(ctx, redfish.VirtualCD, &cd); err != nil {
		return err
	}
	if cd.ConnectedVia == "Applet" {
		return errRemoteConsole
	}

	r.step("Rendering answer.toml")
	answerTOML, err := answer.Render(answer.Values{
		Keyboard: c.Keyboard, Country: c.Country, FQDN: c.FQDN(), Mailto: c.Mailto, Timezone: c.Timezone,
		RootPasswordHashed: cryptpw.RootPasswordHash(c.RootPassword, c.Hostname),
		CIDR:               c.StaticIP, DNS: c.DNS, Gateway: c.Gateway,
		MACFilter: macFilter, DiskModel: c.DiskModel,
	})
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(r.WorkDir, "answer.toml"), []byte(answerTOML), 0o600); err != nil {
		return err
	}
	if err := r.Assist(ctx, r.WorkDir, "validate-answer", "answer.toml"); err != nil {
		return err
	}

	isoName := answer.ISOName(c.Hostname, iso.Version(), iso.SHA256, answerTOML)
	r.step("Checking Azure Blob for a matching custom ISO")
	if r.Store.Exists(ctx, isoName) {
		r.Log("Found a custom ISO for this exact config and release - reusing it.")
	} else {
		r.Log("No matching custom ISO - building one.")
		if err := r.buildISO(ctx, isoName); err != nil {
			return err
		}
	}
	// The blob URL is never logged: it is an anonymous download link to an
	// ISO that carries the root password hash.
	r.Log("Custom ISO ready on Azure Blob (%s, Proxmox VE %s).", c.Hostname, iso.Version())

	r.step("Setting a persistent boot override to the virtual CD")
	// Continuous (not Once) takes precedence over the whole BootOrder on
	// every boot, so a previous installation's UEFI entry cannot win.
	if err := r.ILO.Patch(ctx, redfish.System, map[string]any{
		"Boot": redfish.Boot{OverrideTarget: "Cd", OverrideEnabled: "Continuous"},
	}); err != nil {
		if se, ok := errors.AsType[*redfish.StatusError](err); ok && se.Status >= 400 && se.Status < 500 {
			return err // iLO refused it: nothing changed, nothing to undo
		}
		return r.abort(ctx, err)
	}
	if sys, err = r.system(ctx); err != nil {
		return r.abort(ctx, err)
	}
	if err := checkOverride(sys.Boot); err != nil {
		return r.abort(ctx, err)
	}

	r.step("Moving local-disk boot entries to the end of the BootOrder")
	// The override is not a guarantee: if the virtual media is not ready in
	// time, the firmware falls through to the BootOrder and would start the
	// old system. Disk entries (UefiDevicePath "HD(...") go last, so such a
	// fallback reaches USB/PXE, which fail cleanly.
	order, err := r.diskEntriesLast(ctx, sys.Boot.Order)
	if err != nil {
		return r.abort(ctx, err)
	}
	if slices.Equal(order, sys.Boot.Order) {
		r.Log("BootOrder already has the disk entries last: %v", order)
	} else {
		r.Log("Reordered BootOrder: %v", order)
		err := r.ILO.Patch(ctx, redfish.System, map[string]any{"Boot": redfish.Boot{Order: order}})
		if se, ok := errors.AsType[*redfish.StatusError](err); ok && se.Status >= 400 && se.Status < 500 {
			// Only an extra safeguard on top of the override: continue.
			r.Log("WARNING: iLO refused the new BootOrder (%v) - continuing with the boot override alone.", err)
		} else if err != nil {
			return r.abort(ctx, err)
		}
	}

	r.step("Mounting the custom ISO as virtual CD")
	// Re-read: the ISO build may have taken minutes. Eject only what is
	// mounted (an empty drive answers the eject with a meaningless error).
	cd = redfish.VirtualMedia{}
	if err := r.ILO.Get(ctx, redfish.VirtualCD, &cd); err != nil {
		return r.abort(ctx, err)
	}
	if cd.ConnectedVia == "Applet" {
		return r.abort(ctx, errRemoteConsole)
	}
	if cd.Inserted {
		if err := r.ILO.Post(ctx, redfish.EjectMedia, map[string]any{}); err != nil {
			r.Log("(eject of the previous media failed - continuing: %v)", err)
		}
	}
	isoURL := r.Store.URL(isoName)
	if err := r.ILO.Post(ctx, redfish.InsertMedia, map[string]any{"Image": isoURL}); err != nil {
		if se, ok := errors.AsType[*redfish.StatusError](err); ok && strings.HasSuffix(se.MessageID, "MaxVirtualMediaConnectionEstablished") {
			err = fmt.Errorf("%w - another virtual media connection (e.g. an iLO Remote Console) uses the drive; close it or reset iLO", err)
		}
		return r.abort(ctx, err)
	}
	if err := r.waitForMedia(ctx, isoURL); err != nil {
		return r.abort(ctx, err)
	}

	r.step("Re-checking the boot override")
	if sys, err = r.system(ctx); err != nil {
		return r.abort(ctx, err)
	}
	if err := checkOverride(sys.Boot); err != nil {
		return r.abort(ctx, fmt.Errorf("%w - refusing to reboot into an uncertain boot target", err))
	}

	r.step("Power-cycling the host")
	var reset string
	switch sys.PowerState {
	case "On":
		reset = "ForceRestart"
	case "Off":
		reset = "On"
	default:
		return r.abort(ctx, fmt.Errorf("unexpected PowerState %q", sys.PowerState))
	}
	if err := r.ILO.Post(ctx, redfish.Reset, map[string]any{"ResetType": reset}); err != nil {
		return r.abort(ctx, fmt.Errorf("%s failed, the installer was never started: %w", reset, err))
	}

	r.step("Waiting %s, then clearing the boot override", r.Timing.ClearAfter)
	if err := r.clearAfterReset(ctx); err != nil {
		return err
	}

	r.step("Install handed off - not waiting for completion")
	r.Log("The unattended install keeps running on its own (typically 15-25 min, incl. one reboot).")
	r.Log("Check the result at https://%s/ (root / PVE_ROOT_PASSWORD) or in the iLO Remote Console.", net.JoinHostPort(c.IP(), "8006"))
	r.Log("The ISO stays mounted (the installer still reads it). Once the web UI is up, eject it in iLO")
	r.Log("(Virtual Media -> Eject): a later boot that falls through to the virtual CD would reinstall.")
	return nil
}

// system reads Systems/1 into a fresh value: fields missing from one
// answer must never be taken from an earlier one.
func (r *Runner) system(ctx context.Context) (redfish.ComputerSystem, error) {
	var sys redfish.ComputerSystem
	err := r.ILO.Get(ctx, redfish.System, &sys)
	return sys, err
}

func checkOverride(b redfish.Boot) error {
	if b.OverrideEnabled != "Continuous" || b.OverrideTarget != "Cd" {
		return fmt.Errorf("boot override is %s/%s, expected Continuous/Cd", b.OverrideEnabled, b.OverrideTarget)
	}
	return nil
}

func (r *Runner) diskEntriesLast(ctx context.Context, order []string) ([]string, error) {
	var options redfish.Collection
	if err := r.ILO.Get(ctx, redfish.BootOptions, &options); err != nil {
		return nil, err
	}
	disk := map[string]bool{}
	for _, m := range options.Members {
		if !strings.HasPrefix(m.ID, redfish.BootOptions) {
			return nil, fmt.Errorf("unexpected boot option reference %q", m.ID)
		}
		var opt redfish.BootOption
		if err := r.ILO.Get(ctx, m.ID, &opt); err != nil {
			return nil, err
		}
		if strings.HasPrefix(opt.UefiDevicePath, "HD(") {
			disk[opt.Reference] = true
		}
	}
	out := make([]string, 0, len(order))
	for _, last := range []bool{false, true} {
		for _, ref := range order {
			if disk[ref] == last {
				out = append(out, ref)
			}
		}
	}
	return out, nil
}

func (r *Runner) waitForMedia(ctx context.Context, isoURL string) error {
	var media redfish.VirtualMedia
	for i := range r.Timing.MediaPolls {
		if i > 0 {
			if err := r.Sleep(ctx, 5*time.Second); err != nil {
				return err
			}
		}
		media = redfish.VirtualMedia{}
		if err := r.ILO.Get(ctx, redfish.VirtualCD, &media); err != nil {
			r.Log("(reading the virtual media failed, retrying: %v)", err)
			continue
		}
		if media.Inserted && media.Image == isoURL {
			return nil
		}
	}
	// The returned image URL is not logged (it may carry a token).
	return fmt.Errorf("virtual CD does not show the custom ISO (Inserted=%v, image matches: %v)", media.Inserted, media.Image == isoURL)
}

func (r *Runner) buildISO(ctx context.Context, isoName string) error {
	iso := r.stockISO
	source := filepath.Join(r.WorkDir, "source.iso")

	r.step("Fetching the stock ISO %s (SHA-256 verified)", iso.Name)
	// enterprise.proxmox.com throttles cloud IP ranges, so the primary
	// source is the Blob mirror (same file name), Proxmox the fallback.
	sum, err := blob.Download(ctx, r.Store.HTTP, r.Store.URL(iso.Name), source, "the Azure Blob mirror", r.Log)
	switch {
	case err != nil:
		r.Log("No usable Azure Blob mirror (%v) - falling back to %s.", err, r.Cfg.ISOBaseURL)
	case sum != iso.SHA256:
		r.Log("The Azure Blob mirror failed SHA-256 verification - falling back to %s.", r.Cfg.ISOBaseURL)
	default:
		r.Log("Using the verified stock ISO from the Azure Blob mirror.")
	}
	if err != nil || sum != iso.SHA256 {
		sum, err = blob.Download(ctx, r.HTTP, r.Cfg.ISOBaseURL+iso.Name, source, r.Cfg.ISOBaseURL, r.Log)
		if err != nil {
			return err
		}
		if sum != iso.SHA256 {
			return fmt.Errorf("downloaded ISO has SHA-256 %s, expected %s - corrupted or throttled; seed %s on the Blob mirror from another network (see README)", sum, iso.SHA256, iso.Name)
		}
		r.Log("Downloaded ISO verified - re-populating the Azure Blob mirror.")
		if err := r.Store.Upload(ctx, iso.Name, "the stock ISO mirror", source); err != nil {
			return err
		}
	}

	r.step("Embedding the answer file into a custom ISO")
	// Generic local name: prepare-iso echoes it.
	if err := r.Assist(ctx, r.WorkDir, "prepare-iso", "source.iso", "--fetch-from", "iso",
		"--answer-file", "answer.toml", "--output", "custom.iso"); err != nil {
		return err
	}
	_ = os.Remove(source)

	r.step("Uploading the custom ISO to Azure Blob")
	return r.Store.Upload(ctx, isoName, "the custom ISO", filepath.Join(r.WorkDir, "custom.iso"))
}

// clearOverride disables the boot override and reads it back (a 2xx alone
// may be a queued change).
// clearOverride disables the boot override and confirms it by reading it
// back. The state decides, not the PATCH answer: iLO may apply a PATCH whose
// answer times out, and then refuses every further one with HTTP 400.
func (r *Runner) clearOverride(ctx context.Context) error {
	if sys, err := r.system(ctx); err == nil && sys.Boot.OverrideEnabled == "Disabled" {
		return nil
	}
	patchErr := r.ILO.Patch(ctx, redfish.System, map[string]any{"Boot": redfish.Boot{OverrideEnabled: "Disabled"}})
	sys, err := r.system(ctx)
	if err == nil && sys.Boot.OverrideEnabled == "Disabled" {
		return nil
	}
	if patchErr != nil {
		return patchErr
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("read back BootSourceOverrideEnabled=%s", sys.Boot.OverrideEnabled)
}

// abort tries to clear the override after a failure, so a later reboot does
// not boot whatever is (or isn't) mounted. It works even after ctx was
// cancelled.
func (r *Runner) abort(ctx context.Context, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	var last error
	for i := range r.Timing.AbortAttempts {
		if i > 0 {
			if err := r.Sleep(ctx, r.Timing.RetryEvery); err != nil {
				break
			}
		}
		if last = r.clearOverride(ctx); last == nil {
			r.Log("Boot override cleared.")
			return cause
		}
	}
	return fmt.Errorf("%w; could not clear the boot override (%w) - clear it in iLO NOW", cause, last)
}

func (r *Runner) clearAfterReset(ctx context.Context) error {
	resetAt := r.Now()
	if err := r.Sleep(ctx, r.Timing.ClearAfter); err != nil {
		// Cancelled (e.g. the CI job): clear right away, while the process
		// still runs - otherwise the installer's own reboot reinstalls.
		return r.abort(ctx, fmt.Errorf("cancelled while waiting to clear the boot override: %w", err))
	}
	// Once clearing has started, it is not interrupted.
	ctx = context.WithoutCancel(ctx)
	deadline := resetAt.Add(r.Timing.ClearDeadline)
	var last error
	for r.Now().Before(deadline) {
		last = r.clearOverride(ctx)
		if last == nil {
			r.Log("Cleared the boot override %s after the reset.", r.Now().Sub(resetAt).Round(time.Second))
			return nil
		}
		if se, ok := errors.AsType[*redfish.StatusError](last); ok && (se.Status == 401 || se.Status == 403) {
			break // permanent
		}
		r.Log("(clearing the boot override failed, retrying: %v)", last)
		if err := r.Sleep(ctx, min(r.Timing.RetryEvery, max(0, deadline.Sub(r.Now())))); err != nil {
			return err
		}
	}
	return fmt.Errorf("could not clear the boot override (last result: %w) - clear it in iLO NOW (Boot Order -> boot override -> None), "+
		"otherwise the installer's own reboot starts the install again", last)
}
