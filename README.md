<p align="center">
  <img src=".github/assets/banner.svg" alt="proxmox-fleet-provisioning - unattended Proxmox VE installs for HPE ProLiant fleets" width="100%">
</p>

<p align="center">
  <a href="https://github.com/modul-i-ch-190/proxmox-fleet-provisioning/actions/workflows/ci.yml"><img src="https://github.com/modul-i-ch-190/proxmox-fleet-provisioning/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue.svg" alt="License: MIT"></a>
  <img src="https://img.shields.io/badge/go-1.27-blue.svg" alt="Go 1.27">
  <img src="https://img.shields.io/badge/Proxmox%20VE-9.x-orange.svg" alt="Proxmox VE 9.x">
</p>

# proxmox-fleet-provisioning

Unattended [Proxmox VE](https://www.proxmox.com/en/proxmox-virtual-environment)
installation for a fleet of identical HPE ProLiant DL160 Gen10 servers - driven entirely
through the iLO Redfish API, started from GitHub Actions (or GitLab CI).

One pipeline run reinstalls one server: it builds a per-host auto-install ISO
from the latest signed Proxmox VE release, mounts it as iLO virtual media and
reboots the host into a fully unattended installation.

## Contents

- [Features](#features)
- [How it works](#how-it-works)
- [Requirements](#requirements)
- [Quick start](#quick-start)
- [Configuration](#configuration)
- [Usage](#usage)
- [Operations](#operations)
- [Troubleshooting](#troubleshooting)
- [Security](#security)
- [Design notes](#design-notes)
- [Limitations](#limitations)
- [Development](#development)
- [License](#license)

## Features

- **Zero-touch install** - hostname, static IP, disk and NIC selection come
  from an [automated-install answer file](https://pve.proxmox.com/wiki/Automated_Installation);
  the NIC's MAC is discovered live via Redfish on every run.
- **Always the latest release** - picks the newest Proxmox VE 9 ISO from
  Proxmox's GPG-signed `SHA256SUMS` and verifies the download against it.
- **Fast repeat runs** - per-host ISOs are content-addressed and cached on
  Azure Blob Storage; an unchanged config skips download and rebuild.
- **Safe by default** - hardware model check, blocked iLO ports, no
  plaintext root password in the ISO, no secrets or infrastructure details
  in the repository or in public logs.
- **Minimal footprint** - one static Go binary (`pvefleetctl`) in a slim
  Debian image next to `proxmox-auto-install-assistant`; no Azure CLI, no
  gpg or openssl needed.

## How it works

```mermaid
flowchart LR
    A[Run workflow] --> B[Resolve latest signed<br/>Proxmox VE release]
    B --> C[iLO: check model,<br/>read NIC MAC]
    C --> D[Render answer.toml]
    D --> E{Custom ISO<br/>cached?}
    E -- no --> F[Build ISO from verified<br/>stock ISO, upload to Blob]
    E -- yes --> G
    F --> G[iLO: set boot override,<br/>mount ISO, power-cycle]
    G --> H[Clear boot override<br/>after ~5 min]
    H --> I[Installer finishes<br/>on its own]
```

1. **Release** - fetch `SHA256SUMS` + `SHA256SUMS.asc` from
   `enterprise.proxmox.com`, verify the signature with the Proxmox release
   key and pick the newest `proxmox-ve_9.x-y.iso` (fallback: the last known
   release built into `pvefleetctl`).
2. **Check the server** - verify the hardware model and read the MAC of
   the cabled NIC. Nothing on the server is changed yet.
3. **Answer file** - render the answer file template with the run's values,
   the live NIC MAC and a SHA-512-crypt hash of the root password.
4. **Custom ISO** - reuse `<hostname>-pve<release>-<hash>.iso` from Azure
   Blob if it exists; otherwise take the stock ISO (from the Blob mirror,
   else from Proxmox), verify its SHA-256, embed the answer file with
   `proxmox-auto-install-assistant` and upload the result.
5. **Install** - set a persistent boot override to the virtual CD, move
   stale disk boot entries to the end of the boot order, mount the ISO via
   Redfish virtual media and power-cycle the host. If any of this fails,
   the boot override is cleared again. After ~5 minutes the job clears the boot override and ends; the
   installation completes on the host by itself (~15-25 minutes).

## Requirements

| Component | Requirement |
|---|---|
| Servers | HPE ProLiant DL160 Gen10 with iLO 5 (the model is checked before any change), Redfish reachable over HTTPS from the runner, identical system disk model across the fleet |
| iLO account | Privileges for virtual media, power control and boot settings |
| Azure Storage | A storage account with a container (default `iso`) that allows **anonymous read of blobs** (iLO mounts the ISO by URL), plus a container SAS token with **create + write** only |
| CI | GitHub Actions (primary) or GitLab CI (alternative); hosted runners are fine |

## Quick start

### 1. Azure storage

Run once, e.g. in Azure Cloud Shell or with a local `az`. Adjust the four
values in the first lines, then copy and paste the **whole block** at
once: it sets the values first and reuses them in every command. New
storage accounts block anonymous access by default; the ISO container
needs it because iLO mounts the ISO by URL.

```sh
RG=rg-example                # resource group (must exist)
SA=stpvefleetexample         # storage account: 3-24 lowercase letters/digits
LOC=switzerlandnorth         # Azure region
EXPIRY=2027-05-31            # SAS token expiry (yyyy-mm-dd)

az storage account create -g "$RG" -n "$SA" -l "$LOC" \
  --sku Standard_LRS --kind StorageV2 --min-tls-version TLS1_2 \
  --allow-blob-public-access true --allow-shared-key-access true -o none
key=$(az storage account keys list -g "$RG" -n "$SA" \
  --query "[0].value" -o tsv)
az storage container create --account-name "$SA" --account-key "$key" \
  -n iso --public-access blob -o none
az storage account show -g "$RG" -n "$SA" \
  --query "{tls:minimumTlsVersion,anonymousRead:allowBlobPublicAccess}" -o tsv
echo "SAS token (AZURE_SAS_TOKEN):"
az storage container generate-sas --account-name "$SA" --account-key "$key" \
  -n iso --permissions cw --https-only --expiry "$EXPIRY" -o tsv
unset key
```

The check in the middle must print `TLS1_2  True`. The last command prints
the SAS token - one line like
`se=2027-05-31&sp=cw&spr=https&sv=2026-04-06&sr=c&sig=...`. Use it exactly
as printed: nothing in front of it (no `?`, no extra `sv=`), no quotes,
nothing cut off at the end. Put it straight into the secret, not into
chats or files.
The account key is only needed for these commands and is never stored
anywhere else.

### 2. Settings

- **GitHub** - **Settings → Environments → New environment `pve-fleet`**,
  restrict **Deployment branches** to `main`, optionally add **Required
  reviewers**, then add the [required settings](#required-fleet-wide).
- **Local run** - put the same settings into an env file instead (see
  [Local run](#local-run-macos-linux-windows)).

`AZURE_STORAGE_ACCOUNT` and `AZURE_SAS_TOKEN` belong together: after
creating a new storage account, update **both** - in `pve-fleet` and in
every local env file. Keep each setting in one place only: the workflow
uses a variable before a secret of the same name, so an old variable hides
a corrected secret.

### 3. Check before the first run

- [ ] The server is an HPE ProLiant DL160 Gen10 (anything else is refused).
- [ ] iLO answers on `https://<ilo-host>:<port>/redfish/v1/` from where
      the run starts (GitHub-hosted runner or your machine).
- [ ] `ILO_USER` may use virtual media, power control and boot settings.
- [ ] `ILO_BLOCKED_PORTS` lists every iLO port of non-Proxmox systems
      behind the same iLO host.
- [ ] `PVE_NIC_INDEX` is the cabled NIC (iLO: **System Information →
      Network**, or `/redfish/v1/Systems/1/EthernetInterfaces/`).
- [ ] The system disk model matches `PVE_DISK_MODEL`, and it is the only
      disk of that model.
- [ ] `AZURE_STORAGE_ACCOUNT` names the current storage account and
      `AZURE_SAS_TOKEN` was generated for it.
- [ ] Nothing on the server's disk needs to be kept - it is wiped.

### 4. Deploy

- **GitHub** - **Actions → Deploy Proxmox VE → Run workflow**, enter
  hostname, IP and iLO URL, approve the deployment.
- **Local** - `docker run ... pvefleetctl provision` (see
  [Local run](#local-run-macos-linux-windows)).

The first run downloads the stock ISO (~1.6 GB). If Proxmox throttles a
hosted runner, seed the Blob mirror once (see [Operations](#operations)).

### 5. Finish

After ~20 minutes log in at `https://<ip>:8006` as `root`, then eject the
virtual media in iLO (**Virtual Media → Eject**).

## Configuration

All settings are environment variables with the same names in both
pipelines. Nothing environment-specific is committed - the examples below
are placeholders.

### Per run

Entered when starting a deployment.

| Variable | Example | Description |
|---|---|---|
| `PVE_HOSTNAME` | `pve-node15` | Host name; the FQDN becomes `<PVE_HOSTNAME>.<PVE_DOMAIN>` |
| `PVE_STATIC_IP` | `192.0.2.35/24` | Static IP in CIDR notation |
| `ILO_URL` | `https://ilo.example.com:4415` | iLO base URL, `https://` required |
| `PVE_NIC_INDEX` | `1` | Optional: Redfish `EthernetInterfaces` index of the cabled NIC |

### Required (fleet-wide)

| Variable | Secret | Example / description |
|---|---|---|
| `ILO_USER` | optional | `ilo-admin` |
| `ILO_PASSWORD` | **yes** | Password of `ILO_USER` |
| `PVE_ROOT_PASSWORD` | **yes** | Proxmox root password, 8-256 bytes; only its hash ends up in the ISO |
| `PVE_GATEWAY` | optional | `192.0.2.1` |
| `PVE_DNS` | optional | `198.51.100.10` (one resolver) |
| `PVE_DOMAIN` | optional | `example.internal` |
| `PVE_MAILTO` | optional | `admin@example.internal` |
| `AZURE_STORAGE_ACCOUNT` | optional | Storage account name |
| `AZURE_SAS_TOKEN` | **yes** | Container SAS token, create + write only, exactly as `az` prints it (`se=...&sp=cw&...&sig=...`) |

*optional*: may be a plain variable; storing it as a secret keeps it masked
in public logs.

### Optional

| Variable | Default | Description |
|---|---|---|
| `ILO_BLOCKED_PORTS` | *(none)* | Comma-separated iLO ports that must never be reinstalled, e.g. `4411` - strongly recommended if non-Proxmox systems share the iLO host |
| `PROXMOX_MAJOR` | `9` | Proxmox VE major version to track |
| `PROXMOX_ISO_NAME` + `PROXMOX_ISO_SHA256` | *(latest)* | Pin a release, e.g. `proxmox-ve_9.3-1.iso` + its SHA-256; set both or neither |
| `PROXMOX_ISO_BASE_URL` | `https://enterprise.proxmox.com/iso/` | Source of `SHA256SUMS` and ISOs |
| `PROXMOX_KEYRING` | `/usr/share/keyrings/proxmox-release-trixie.gpg` | Key used to verify `SHA256SUMS` |
| `AZURE_CONTAINER` | `iso` | Blob container |
| `PVE_DISK_MODEL` | `Samsung SSD 870 QVO 1TB` | Target disk model (udev `ID_MODEL`, spaces allowed) |
| `PVE_TIMEZONE` | `Europe/Zurich` | Time zone |
| `PVE_KEYBOARD` | `de-ch` | Keyboard layout |
| `PVE_COUNTRY` | `ch` | Country code |

## Usage

### GitHub Actions

| Workflow | Trigger | Jobs |
|---|---|---|
| `ci.yml` | push to `main`, pull requests | `lint` (golangci-lint, `go mod tidy`), `test` (`go test -race`), `build-image` (incl. smoke test) |
| `deploy-pve.yml` | manual (**Run workflow**) | `deploy` in environment `pve-fleet` |

- Start one run per server. Runs against different servers can run in
  parallel; runs against the same iLO URL are queued.
- The container image is built inside the job (with the GitHub Actions
  cache); no registry is involved.
- A green job means the installation was handed off to the server, not that
  it finished - check the web UI or the iLO Remote Console afterwards.

### GitLab CI (alternative)

`.gitlab-ci.yml` provides the same flow: `validate` (`validate:lint` with a
code-quality report, `validate:test`) → `build` (pushes the image, tagged
with the commit SHA, to the project registry) → `deploy` (runs that image).

1. **Settings → CI/CD → Variables** - add the fleet-wide settings; secrets
   as **masked + protected**.
2. **CI/CD → Pipelines → Run pipeline** - fill in the three per-run fields
   (they default to harmless placeholders), then start the manual
   `deploy:pve` job.

### Local run (macOS, Linux, Windows)

Runs the same container image on your machine - no pipeline needed. It
needs Docker (Docker Desktop on macOS/Windows, Docker Engine on Linux),
the image runs natively on Intel/AMD and Apple Silicon. Your machine must
reach iLO (HTTPS), Azure Blob and `enterprise.proxmox.com`.

1. Build the image from a clone of this repository:
   ```sh
   git clone https://github.com/modul-i-ch-190/proxmox-fleet-provisioning.git
   cd proxmox-fleet-provisioning
   docker build -t pvefleetctl go
   ```
2. Create an env file **outside the repository**, e.g. `~/pve-fleet.env`,
   with one `NAME=value` per line, no quotes (all
   [required settings](#required-fleet-wide) plus the per-run values):
   ```sh
   PVE_HOSTNAME=pve-node15
   PVE_STATIC_IP=192.0.2.35/24
   ILO_URL=https://ilo.example.com:4415
   ILO_USER=ilo-admin
   ILO_PASSWORD=...
   PVE_ROOT_PASSWORD=...
   PVE_GATEWAY=192.0.2.1
   PVE_DNS=198.51.100.10
   PVE_DOMAIN=example.internal
   PVE_MAILTO=admin@example.internal
   AZURE_STORAGE_ACCOUNT=<account>
   AZURE_SAS_TOKEN=se=2027-05-31&sp=cw&spr=https&sv=2026-04-06&sr=c&sig=...
   ILO_BLOCKED_PORTS=4411
   ```
   It holds passwords: restrict it (`chmod 600 ~/pve-fleet.env`), and never
   paste it into chats or tickets. To put the token in without typing it,
   copy the line `az` printed and run on macOS:
   ```sh
   sed -i '' '/^AZURE_SAS_TOKEN=/d' ~/pve-fleet.env
   printf 'AZURE_SAS_TOKEN=%s\n' "$(pbpaste)" >> ~/pve-fleet.env
   ```
   On Linux use `sed -i '/^AZURE_SAS_TOKEN=/d'` and `xclip -o -sel clip`
   instead of `pbpaste`.
3. Run it - macOS/Linux:
   ```sh
   docker run --rm --env-file ~/pve-fleet.env pvefleetctl pvefleetctl provision
   ```
   Windows (PowerShell):
   ```powershell
   docker run --rm --env-file "$HOME\pve-fleet.env" pvefleetctl pvefleetctl provision
   ```

Keep the terminal open and the machine awake until the run ends (~6-10
minutes, longer when the ISO is built): it clears the boot override about
5 minutes after the reset. Ctrl+C clears the override too. Unlike the
GitHub workflow, nothing stops two local runs against the same server -
start one at a time.

## Operations

**New Proxmox releases** are picked up automatically within the configured
major version. The stock ISO is mirrored to the Blob container under its
original name (e.g. `proxmox-ve_9.3-1.iso`). Proxmox throttles downloads
from cloud IP ranges, so if a hosted runner can't fetch a new release, seed
the mirror once from another network. `pvefleetctl release` prints the
release a run would use with its verified SHA-256 (from the image, so the
Proxmox key is in place); check the download against it:

```sh
docker run --rm pvefleetctl pvefleetctl release
sha256sum proxmox-ve_<version>.iso   # macOS: shasum -a 256, Windows: Get-FileHash
RG=rg-example; SA=stpvefleetexample; ISO=proxmox-ve_9.3-1.iso
key=$(az storage account keys list -g "$RG" -n "$SA" \
  --query "[0].value" -o tsv)
az storage blob upload --account-name "$SA" --account-key "$key" \
  -c iso -n "$ISO" -f "$ISO"
unset key
```

If even `SHA256SUMS` can't be fetched, runs fall back to `release.Fallback`
in `go/internal/release/release.go`; bump name and SHA-256 together. A new
**major** version (e.g. 10) requires updating `PROXMOX_MAJOR`,
`go/Dockerfile` (Debian/Proxmox repository) and the fallback together.

**Cleanup** - every config change or release produces a new custom ISO;
old ones (and old stock ISOs) are not deleted automatically. Remove them
from the container occasionally.

**SAS token** - the token expires; regenerate it before then (see
[Quick start](#quick-start)) and update the secret. The account key is only
needed for that command and is never stored in the pipeline. If a token
leaked, renew the account key it was signed with (`az storage account keys
renew --key key1`) - that invalidates every token signed with it; sign the
new token with the other key first.

## Troubleshooting

Every error before "Setting a persistent boot override" leaves the server
untouched. After that, a failure tries to clear the override again: the log
says "Boot override cleared." - or "could not clear the boot override", and
then it must be cleared in iLO before the server reboots.

| Error | Cause | Fix |
|---|---|---|
| `lookup ilo.example.com ... no such host` | Placeholder values still in the settings | Set the real values (local run: the env file) |
| `GET /redfish/v1/Systems/1/: context deadline exceeded` | iLO not reachable from where the run starts | Check with `curl -sk https://<ilo-host>:<port>/redfish/v1/`; use a network that reaches iLO |
| `AZURE_SAS_TOKEN ... malformed`, `lacks "sig"`, `sets ... twice` | Token changed while copying (prefix, quotes, cut off) | Paste it exactly as `az` printed it |
| `lookup <account>.blob.core.windows.net ... no such host` | `AZURE_STORAGE_ACCOUNT` names a storage account that does not exist (e.g. a deleted one) | Set the current account name - and the token generated for it |
| `upload of ... failed: HTTP 403` | SAS token invalid: wrong account, signed with a renewed key, expired, missing create/write | Generate a new token (see [Quick start](#1-azure-storage)) |
| `an iLO Remote Console holds the virtual CD/DVD drive` or `MaxVirtualMediaConnectionEstablished` | A Remote Console has the virtual drive connected (`ConnectedVia: Applet`) | Disconnect the drive in that console (**Virtual Drives**), close it, or reset iLO (**Information → Diagnostics → Reset iLO**; the servers keep running) |
| `downloaded ISO has SHA-256 ..., expected ...` | Proxmox throttles the runner's network | Seed the Blob mirror from another network (see [Operations](#operations)) |
| `could not clear the boot override ... clear it in iLO NOW` | iLO kept refusing the change | In iLO: **Boot Order → boot override → None**, otherwise the installer's own reboot starts the install again |

To see what holds the virtual CD (asks for the iLO password):

```sh
ILO=https://<ilo-host>:<port>
curl -sk -u <ilo-user> "$ILO/redfish/v1/Managers/1/VirtualMedia/2/" \
  | grep -oE '"(Inserted|ConnectedVia)":[^,]*'
```

## Security

- **No secrets in the image or repository** - all settings come from CI
  secrets/variables.
- **Root password** is stored in the ISO only as a SHA-512-crypt hash
  (`root-password-hashed`), salted per host.
- **Least-privilege storage access** - the pipeline only holds a
  create+write SAS token for one container.
- **Verified downloads** - `SHA256SUMS` must carry a valid signature from
  the Proxmox release key; every ISO is checked against it. Only the iLO
  connection skips certificate checks (self-signed); Azure and Proxmox are
  verified, so the SAS token never goes over an unverified connection.
- **Guard rails** - `https://` is enforced for iLO and Proxmox URLs, the
  hardware model is checked before anything is changed, and
  `ILO_BLOCKED_PORTS` protects non-Proxmox systems.
- **Public logs** - the deploy job masks hostname, IP and iLO host, and the
  anonymous ISO URL is never logged.
- **Supply chain** - actions and base images are pinned by commit SHA /
  digest, workflows run with `contents: read`, the Proxmox key is fetched
  with a pinned checksum, and the container runs as an unprivileged user.
- **Deployment control** - the `pve-fleet` environment only accepts `main`
  and can require an approval before every reinstall.

## Design notes

**Disk selection by model.** The answer file selects the target disk by
udev `ID_MODEL` (`PVE_DISK_MODEL`; spaces become underscores, as udev
reports them) instead of the serial number. This avoids waiting for iLO's
drive inventory, which is only populated a while after power-on.

**Persistent boot override.** A server may still carry a previous
installation whose UEFI entry comes first in the boot order.
`pvefleetctl` therefore sets `BootSourceOverrideEnabled=Continuous` to `Cd`
before the reboot and verifies it twice. It is set only once the ISO is
ready, and cleared again if a later step fails.

**Disk entries moved last.** If the virtual media isn't ready in time, the
firmware can silently fall back to the boot order and start the old system.
All entries whose `UefiDevicePath` starts with `HD(` are moved to the end,
so a failed override falls through to USB/PXE instead. Redfish can't delete
boot entries, hence reordering. The new installation's entry is added at
the front by the firmware.

**Override cleared early.** The installer reboots into the new system
partway through. Since `Continuous` applies to every boot, the override is
cleared after ~5 minutes - after the installer has started, long before it
finishes - retrying while iLO reports `UnableToModifyDuringSystemPOST`.

**No completion check.** Hosted runners can't reach port 8006 of the
servers, so the job ends after the handoff instead of polling the web UI.
The ISO stays mounted because the running installer still reads from it.

## Limitations

- The disk filter matches every disk of that model - fine for servers with
  exactly one system disk; otherwise use a more specific filter (e.g.
  `ID_SERIAL_SHORT`) in `go/internal/answer/answer.toml.tmpl`.
- Only one DNS resolver can be set in `answer.toml`.
- The virtual media has to be ejected manually after the installation (or
  by the next run); a later fallback boot from it would reinstall.
- The job does not report whether the installation succeeded.

## Development

Requires Go 1.27 (see `go/go.mod`):

```sh
cd go
go test -race ./...
golangci-lint run ./...
docker build -t pvefleetctl:dev .
```

| Path | Purpose |
|---|---|
| `go/cmd/pvefleetctl` | Entry point (`provision`, `release`, `version`) |
| `go/internal/provision` | The provisioning flow and boot override handling |
| `go/internal/redfish` | Minimal iLO Redfish client |
| `go/internal/release` | Stock ISO selection, `SHA256SUMS` signature check |
| `go/internal/answer` | Answer file template (embedded) and ISO naming |
| `go/internal/cryptpw` | SHA-512-crypt for `root-password-hashed` |
| `go/internal/blob`, `go/internal/config` | Azure Blob transfers, settings |
| `go/Dockerfile` | CI image: `debian:trixie-slim` + `xorriso`, `proxmox-auto-install-assistant` and the binary |

The tests use fake iLO, Blob and download servers, throwaway OpenPGP keys
and, if installed, `openssl` to cross-check the password hashes.

## License

[MIT](LICENSE)
