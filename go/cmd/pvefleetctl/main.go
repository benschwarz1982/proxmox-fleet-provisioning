// Command pvefleetctl provisions HPE ProLiant servers with an unattended
// Proxmox VE installation through the iLO Redfish API.
package main

import (
	"os"

	"github.com/modul-i-ch-190/proxmox-fleet-provisioning/go/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:]))
}
