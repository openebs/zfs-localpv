/*
Copyright © 2020 The OpenEBS Authors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"crypto/fips140"
	"flag"
	"fmt"
	"log"
	"os"
	"runtime/debug"

	config "github.com/openebs/zfs-localpv/v2/pkg/config"
	"github.com/openebs/zfs-localpv/v2/pkg/driver"
	"github.com/openebs/zfs-localpv/v2/pkg/version"
	zfs "github.com/openebs/zfs-localpv/v2/pkg/zfs"
	"github.com/spf13/cobra"
	"k8s.io/klog/v2"
)

/*
 * main routine to start the zfs-driver. The same
 * binary is used to controller and agent deployment.
 * they both are differentiated via plugin command line
 * argument. To start the controller, we have to pass
 * --plugin=controller and to start it as agent, we have
 * to pass --plugin=agent.
 */
func main() {
	klog.InitFlags(nil)
	_ = flag.CommandLine.Parse([]string{})
	var config = config.Default()
	var fipsInfo, supportsFIPS bool

	cmd := &cobra.Command{
		Use:   "zfs-driver",
		Short: "driver for provisioning zfs volume",
		Long: `provisions and deprovisions the volume
		    on the node which has zfs pool configured.`,
		Run: func(cmd *cobra.Command, args []string) {
			if cmd.Flags().Changed("supports-fips") {
				if err := checkFIPS(supportsFIPS); err != nil {
					_, _ = fmt.Fprintln(os.Stderr, err)
					os.Exit(1)
				}
			}
			if fipsInfo {
				printFIPS()
				return
			}
			zfs.Init()
			if !cmd.Flags().Changed("nodename") {
				config.Nodename = zfs.NodeID
			}
			run(config)
		},
	}

	cmd.Flags().BoolVar(
		&fipsInfo, "fips-info", false, "Displays the Go FIPS 140-3 mode and Cryptographic Module, and exits",
	)

	cmd.Flags().BoolVar(
		&supportsFIPS, "supports-fips", false,
		"Whether the driver must run in FIPS 140-3 mode, which is set by GODEBUG=fips140: exits with an error "+
			"if its FIPS mode doesn't match. Unset, the FIPS mode isn't checked",
	)

	cmd.Flags().AddGoFlagSet(flag.CommandLine)

	cmd.PersistentFlags().StringVar(
		&config.Nodename, "nodename", "",
		"Nodename to identify the node running this driver, defaults to the node's "+zfs.ZFSTopologyKey+
			" label, else OPENEBS_NODE_NAME",
	)

	cmd.PersistentFlags().StringVar(
		&config.Version, "version", "", "Displays driver version",
	)

	cmd.PersistentFlags().StringVar(
		&config.Endpoint, "endpoint", "unix://csi/csi.sock", "CSI endpoint",
	)

	cmd.PersistentFlags().StringVar(
		&config.DriverName, "name", "zfs.csi.openebs.io", "Name of this driver",
	)

	cmd.PersistentFlags().StringVar(
		&config.PluginType, "plugin", "csi-plugin", "Type of this driver i.e. controller or agent",
	)

	cmd.PersistentFlags().StringArrayVar(
		&config.DefaultFormatOptions, "default-format-options", nil,
		"Extra mkfs options as <fstype>=<space separated options>, used when the storage class "+
			"of the volume does not set formatOptions. Can be given once per filesystem",
	)

	err := cmd.Execute()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "%s", err.Error())
		os.Exit(1)
	}
}

// goFIPS140 returns the GOFIPS140 build setting, which uniquely identifies the frozen Go Cryptographic Module the
// driver was built with.
func goFIPS140() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "GOFIPS140" {
				return s.Value
			}
		}
	}
	return "not set"
}

// goModuleCMVP maps Go Cryptographic Modules, by their GOFIPS140 build setting, to their CMVP certificates (see
// https://go.dev/doc/security/fips140). It's keyed by the build setting rather than fips140.Version() as only some
// iterations of a version are certified, e.g. v1.26.0 only from Go 1.26.12. The binary can't know these: they are
// assigned by NIST after the module is frozen, so keep this in sync with GOFIPS140 in buildscripts/build.sh.
var goModuleCMVP = map[string]string{
	"v1.0.0-c2097c7c":  "#5247",
	"v1.26.0-cd900eea": "#5581",
}

// cmvp returns the CMVP certificate of the Go Cryptographic Module the driver was built with.
func cmvp() string {
	if c, ok := goModuleCMVP[goFIPS140()]; ok {
		return c
	}
	return "none known"
}

// checkFIPS returns an error if the driver's Go FIPS 140-3 mode isn't the one requested by --supports-fips. The mode
// can't be changed at runtime: it's set on startup by GODEBUG=fips140.
func checkFIPS(enable bool) error {
	if fips140.Enabled() == enable {
		return nil
	}
	if enable {
		return fmt.Errorf("--supports-fips=true, but the driver isn't in FIPS 140-3 mode: set GODEBUG=fips140=on")
	}
	return fmt.Errorf("--supports-fips=false, but the driver is in FIPS 140-3 mode: set GODEBUG=fips140=off")
}

// printFIPS prints the Go FIPS 140-3 mode, and the Go Cryptographic Module the driver was built with.
func printFIPS() {
	fmt.Printf("FIPS 140-3 mode:         %t\n", fips140.Enabled())
	fmt.Printf("FIPS 140-3 enforced:     %t\n", fips140.Enforced())
	fmt.Printf("Go Cryptographic Module: %s (GOFIPS140=%s)\n", fips140.Version(), goFIPS140())
	fmt.Printf("CMVP certificate:        %s\n", cmvp())
}

func run(config *config.Config) {
	if config.Version == "" {
		config.Version = version.Current()
	}

	klog.Infof("ZFS Driver Version :- %s - commit :- %s", version.Current(), version.GetGitCommit())
	klog.Infof(
		"FIPS 140-3 mode: %t, enforced: %t, Go Cryptographic Module: %s (GOFIPS140=%s, CMVP certificate: %s)",
		fips140.Enabled(), fips140.Enforced(), fips140.Version(), goFIPS140(), cmvp(),
	)
	klog.Infof(
		"DriverName: %s Plugin: %s EndPoint: %s Node Name: %s",
		config.DriverName,
		config.PluginType,
		config.Endpoint,
		config.Nodename,
	)

	if err := zfs.SetDefaultFormatOptions(config.DefaultFormatOptions); err != nil {
		log.Fatalln(err)
	}

	if len(config.DefaultFormatOptions) > 0 {
		klog.Infof("Default format options: %v", config.DefaultFormatOptions)
	}

	err := driver.New(config).Run()
	if err != nil {
		log.Fatalln(err)
	}
	os.Exit(0)
}
