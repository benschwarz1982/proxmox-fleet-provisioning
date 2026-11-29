package provision

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modul-i-ch-190/proxmox-fleet-provisioning/go/internal/blob"
	"github.com/modul-i-ch-190/proxmox-fleet-provisioning/go/internal/config"
	"github.com/modul-i-ch-190/proxmox-fleet-provisioning/go/internal/redfish"
	"github.com/modul-i-ch-190/proxmox-fleet-provisioning/go/internal/release"
)

var stock = []byte("stock iso bytes")

// fake is iLO, the Blob container and the Proxmox download server in one.
type fake struct {
	mu          sync.Mutex
	model       string
	boot        redfish.Boot
	media       redfish.VirtualMedia
	power       string
	blobs       map[string][]byte
	calls       []string
	insertFails bool
	setFails    bool // PATCH to Continuous is refused
	orderFails  bool // PATCH of BootOrder is refused
	clearFails  int  // PATCHes to Disabled that fail with 400 first
	clearSticky bool // the first PATCH to Disabled applies but answers 400, as do all later ones
}

func (f *fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	body, _ := io.ReadAll(r.Body)
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch p := r.URL.Path; {
	case p == redfish.System && r.Method == http.MethodGet:
		reply(redfish.ComputerSystem{Model: f.model, PowerState: f.power, Boot: f.boot})
	case p == redfish.System && r.Method == http.MethodPatch:
		var in struct{ Boot redfish.Boot }
		_ = json.Unmarshal(body, &in)
		if in.Boot.OverrideEnabled == "Continuous" && f.setFails {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if in.Boot.Order != nil && f.orderFails {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if in.Boot.OverrideEnabled == "Disabled" && f.clearSticky {
			f.boot.OverrideEnabled = "Disabled"
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"@Message.ExtendedInfo":[{"MessageId":"iLO.2.25.InternalErrorWithParam"}]}}`))
			return
		}
		if in.Boot.OverrideEnabled == "Disabled" && f.clearFails > 0 {
			f.clearFails--
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"@Message.ExtendedInfo":[{"MessageId":"iLO.2.15.UnableToModifyDuringSystemPOST"}]}}`))
			return
		}
		if in.Boot.OverrideEnabled != "" {
			f.boot.OverrideEnabled = in.Boot.OverrideEnabled
		}
		if in.Boot.OverrideTarget != "" {
			f.boot.OverrideTarget = in.Boot.OverrideTarget
		}
		if in.Boot.Order != nil {
			f.boot.Order = in.Boot.Order
		}
	case p == redfish.NIC(1):
		reply(redfish.EthernetInterface{MACAddress: "b4:7a:f1:00:00:01"})
	case p == redfish.BootOptions:
		_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Systems/1/BootOptions/1/"},{"@odata.id":"/redfish/v1/Systems/1/BootOptions/2/"}]}`))
	case p == "/redfish/v1/Systems/1/BootOptions/1/":
		reply(redfish.BootOption{Reference: "Boot0001", UefiDevicePath: "HD(1,GPT,...)"})
	case p == "/redfish/v1/Systems/1/BootOptions/2/":
		reply(redfish.BootOption{Reference: "Boot0002", UefiDevicePath: "PciRoot(0x0)/Pci(0x1C,0x0)/MAC(...)"})
	case p == redfish.EjectMedia:
		f.media = redfish.VirtualMedia{}
	case p == redfish.InsertMedia:
		if f.insertFails {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var in struct{ Image string }
		_ = json.Unmarshal(body, &in)
		f.media = redfish.VirtualMedia{Inserted: true, Image: in.Image}
	case p == redfish.VirtualCD:
		reply(f.media)
	case p == redfish.Reset:
		f.power = "On"
	case strings.HasPrefix(p, "/iso/"):
		name := strings.TrimPrefix(p, "/iso/")
		switch r.Method {
		case http.MethodPut:
			if r.URL.Query().Get("sig") != "secret" || r.Header.Get("x-ms-blob-type") != "BlockBlob" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			f.blobs[name] = body
			w.WriteHeader(http.StatusCreated)
		default:
			data, ok := f.blobs[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if r.Method == http.MethodGet {
				_, _ = w.Write(data)
			}
		}
	case p == "/proxmox/proxmox-ve_9.3-1.iso":
		_, _ = w.Write(stock)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fake) called(call string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.calls, call)
}

func setup(t *testing.T, f *fake) *Runner {
	t.Helper()
	if f.blobs == nil {
		f.blobs = map[string][]byte{}
	}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	cfg, err := config.Load(func(k string) string {
		return map[string]string{
			"PVE_HOSTNAME": "pve-node14", "PVE_STATIC_IP": "192.0.2.34/24", "ILO_URL": srv.URL,
			"ILO_USER": "admin", "ILO_PASSWORD": "pw", "PVE_ROOT_PASSWORD": "correct horse",
			"PVE_GATEWAY": "192.0.2.1", "PVE_DNS": "198.51.100.10", "PVE_DOMAIN": "example.internal",
			"PVE_MAILTO": "admin@example.internal", "AZURE_STORAGE_ACCOUNT": "stisos", "AZURE_SAS_TOKEN": "se=2027-05-31&sp=cw&sv=2026-04-06&sr=c&sig=secret",
			"PROXMOX_ISO_BASE_URL": srv.URL + "/proxmox/",
		}[k]
	})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(stock)
	now := time.Unix(0, 0)
	noLog := func(string, ...any) {}
	return &Runner{
		Cfg:     cfg,
		ILO:     redfish.New(cfg.ILOURL, cfg.ILOUser, cfg.ILOPassword),
		Store:   blob.Store{Endpoint: srv.URL, Container: "iso", SASToken: cfg.SASToken, HTTP: srv.Client()},
		HTTP:    srv.Client(),
		Release: release.Resolver{Pin: release.ISO{Name: "proxmox-ve_9.3-1.iso", SHA256: hex.EncodeToString(sum[:])}, Log: noLog},
		WorkDir: t.TempDir(),
		Timing:  Timing{ClearAfter: 5 * time.Minute, ClearDeadline: 15 * time.Minute, RetryEvery: 10 * time.Second, MediaPolls: 2, AbortAttempts: 2},
		Log:     noLog,
		Sleep:   func(_ context.Context, d time.Duration) error { now = now.Add(d); return nil },
		Now:     func() time.Time { return now },
		Assist: func(_ context.Context, dir string, args ...string) error {
			if _, err := os.Stat(filepath.Join(dir, "answer.toml")); err != nil {
				return err
			}
			if args[0] == "prepare-iso" {
				return os.WriteFile(filepath.Join(dir, "custom.iso"), []byte("custom iso"), 0o600)
			}
			return nil
		},
	}
}

func TestRunBuildsAndInstalls(t *testing.T) {
	f := &fake{model: Model, power: "Off", boot: redfish.Boot{Order: []string{"Boot0001", "Boot0002"}}, clearFails: 3}
	r := setup(t, f)
	if err := r.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if string(f.blobs["proxmox-ve_9.3-1.iso"]) != string(stock) {
		t.Error("the verified stock ISO must re-populate the mirror")
	}
	var custom string
	for name := range f.blobs {
		if strings.HasPrefix(name, "pve-node14-pve9.3-1-") {
			custom = name
		}
	}
	if custom == "" || f.media.Image != r.Store.URL(custom) || !f.media.Inserted {
		t.Fatalf("custom ISO not uploaded and mounted: %v %+v", custom, f.media)
	}
	if !slices.Equal(f.boot.Order, []string{"Boot0002", "Boot0001"}) {
		t.Errorf("disk entries must go last: %v", f.boot.Order)
	}
	if f.boot.OverrideEnabled != "Disabled" || f.power != "On" {
		t.Errorf("override %s, power %s", f.boot.OverrideEnabled, f.power)
	}
	answer, _ := os.ReadFile(filepath.Join(r.WorkDir, "answer.toml"))
	if !strings.Contains(string(answer), `filter.ID_NET_NAME_MAC = "*b47af1000001"`) || strings.Contains(string(answer), "correct horse") {
		t.Errorf("answer file:\n%s", answer)
	}
}

func TestRunReusesCachedISO(t *testing.T) {
	f := &fake{model: Model, power: "On", boot: redfish.Boot{Order: []string{"Boot0002"}}}
	r := setup(t, f)
	if err := r.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Second run: the custom ISO exists, nothing is downloaded or built.
	f.calls = nil
	r.Assist = func(_ context.Context, _ string, args ...string) error {
		if args[0] == "prepare-iso" {
			t.Error("cached ISO must not be rebuilt")
		}
		return nil
	}
	if err := r.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.called("GET /proxmox/proxmox-ve_9.3-1.iso") || f.called("GET /iso/proxmox-ve_9.3-1.iso") {
		t.Error("cached ISO must not download the stock ISO")
	}
}

func TestRunRefusesOtherModel(t *testing.T) {
	f := &fake{model: "ProLiant DL380 Gen10"}
	if err := setup(t, f).Run(context.Background()); err == nil || !strings.Contains(err.Error(), "unexpected model") {
		t.Fatalf("got %v", err)
	}
	if f.called("PATCH "+redfish.System) || len(f.blobs) != 0 {
		t.Error("nothing may be changed on another model")
	}
}

func TestRunClearsOverrideOnFailure(t *testing.T) {
	f := &fake{model: Model, power: "On", insertFails: true}
	if err := setup(t, f).Run(context.Background()); err == nil {
		t.Fatal("want an error")
	}
	if f.boot.OverrideEnabled != "Disabled" {
		t.Fatalf("override left at %s", f.boot.OverrideEnabled)
	}
	if f.called("POST " + redfish.Reset) {
		t.Error("must not power-cycle after a failed mount")
	}
}

func TestRunReportsUnclearedOverride(t *testing.T) {
	f := &fake{model: Model, power: "On", clearFails: 1000}
	err := setup(t, f).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "clear it in iLO NOW") {
		t.Fatalf("got %v", err)
	}
}

// Seen on a real iLO 5: the clearing PATCH timed out but was applied, and
// every further PATCH got HTTP 400. The read-back state decides.
func TestRunAcceptsClearedOverrideDespitePatchError(t *testing.T) {
	f := &fake{model: Model, power: "On", clearSticky: true}
	if err := setup(t, f).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.boot.OverrideEnabled != "Disabled" {
		t.Fatalf("override left at %s", f.boot.OverrideEnabled)
	}
}

func TestRunRejectedOverrideChangesNothing(t *testing.T) {
	f := &fake{model: Model, power: "On", setFails: true, boot: redfish.Boot{OverrideEnabled: "Once", OverrideTarget: "Pxe"}}
	if err := setup(t, f).Run(context.Background()); err == nil {
		t.Fatal("want an error")
	}
	if f.boot.OverrideEnabled != "Once" {
		t.Fatalf("a refused change must not clear the existing override, got %s", f.boot.OverrideEnabled)
	}
}

func TestRunSkipsUnchangedBootOrder(t *testing.T) {
	f := &fake{model: Model, power: "On", boot: redfish.Boot{Order: []string{"Boot0002", "Boot0001"}}}
	r := setup(t, f)
	patches := 0
	if err := r.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.calls {
		if c == "PATCH "+redfish.System {
			patches++
		}
	}
	if patches != 2 { // set override, clear override
		t.Fatalf("want 2 PATCHes (no BootOrder write), got %d", patches)
	}
}

func TestRunClearsOverrideWhenCancelledAfterReset(t *testing.T) {
	f := &fake{model: Model, power: "On"}
	r := setup(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	sleep := r.Sleep
	r.Sleep = func(c context.Context, d time.Duration) error {
		if d == r.Timing.ClearAfter {
			cancel()
			return c.Err()
		}
		return sleep(c, d)
	}
	err := r.Run(ctx)
	if err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Fatalf("got %v", err)
	}
	if f.boot.OverrideEnabled != "Disabled" {
		t.Fatalf("override left at %s", f.boot.OverrideEnabled)
	}
}

func TestRunContinuesWhenBootOrderIsRefused(t *testing.T) {
	f := &fake{model: Model, power: "On", orderFails: true, boot: redfish.Boot{Order: []string{"Boot0001", "Boot0002"}}}
	if err := setup(t, f).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !f.called("POST "+redfish.Reset) || f.boot.OverrideEnabled != "Disabled" {
		t.Fatal("a refused BootOrder must not stop the install")
	}
}

func TestRunRefusesDriveHeldByRemoteConsole(t *testing.T) {
	f := &fake{model: Model, power: "On", media: redfish.VirtualMedia{Inserted: true, Image: "irc://", ConnectedVia: "Applet"}}
	err := setup(t, f).Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "Remote Console") {
		t.Fatalf("got %v", err)
	}
	if f.called("PATCH "+redfish.System) || len(f.blobs) != 0 {
		t.Error("nothing may be downloaded or changed while the drive is held")
	}
}
