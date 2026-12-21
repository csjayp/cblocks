/*-
 * Copyright (c) 2020 Christian S.J. Peron
 * All rights reserved.
 *
 * Redistribution and use in source and binary forms, with or without
 * modification, are permitted provided that the following conditions
 * are met:
 *
 * 1. Redistributions of source code must retain the above copyright
 *    notice, this list of conditions and the following disclaimer.
 * 2. Redistributions in binary form must reproduce the above copyright
 *    notice, this list of conditions and the following disclaimer in the
 *    documentation and/or other materials provided with the distribution.
 *
 * THIS SOFTWARE IS PROVIDED BY THE AUTHOR AND CONTRIBUTORS ``AS IS'' AND
 * ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE
 * IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE
 * ARE DISCLAIMED.  IN NO EVENT SHALL THE AUTHOR OR CONTRIBUTORS BE LIABLE
 * FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR CONSEQUENTIAL
 * DAMAGES (INCLUDING, BUT NOT LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS
 * OR SERVICES; LOSS OF USE, DATA, OR PROFITS; OR BUSINESS INTERRUPTION)
 * HOWEVER CAUSED AND ON ANY THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT
 * LIABILITY, OR TORT (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY
 * OUT OF THE USE OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF
 * SUCH DAMAGE.
 */
package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/pflag"
	"gopkg.in/yaml.v3"
)

type CmdArgs struct {
	ManifestPath *string
	Prefix       *string
	StatePath    *string
	StopTimeout  *time.Duration
	DryRun       *bool
}

type PortMapping struct {
	HostPort      string `yaml:"host_port"`
	ContainerPort string `yaml:"container_port"`
	Public        bool   `yaml:"public"`
}

type Volume struct {
	FsType     string `yaml:"type"`
	Origin     string `yaml:"origin"`
	MountPoint string `yaml:"mountpoint"`
	Perms      string `yaml:"perms"`
}

type Cellblock struct {
	Name    string        `yaml:"name"`
	Group   string        `yaml:"group"`
	Image   string        `yaml:"image"`
	Network string        `yaml:"network"`
	Fdescfs bool          `yaml:"fdescfs"`
	Procfs  bool          `yaml:"procfs"`
	Tmpfs   bool          `yaml:"tmpfs"`
	Sysvshm bool          `yaml:"sysvshm"`
	Volumes []Volume      `yaml:"volumes"`
	Ports   []PortMapping `yaml:"ports"`
}

type CmdVec struct {
	Args []string
}

func (c *CmdVec) SetProg(path string) {
	c.Args = make([]string, 0)
	c.Args = append(c.Args, path)
}

func (c *CmdVec) AddBool(option string) {
	comp := "--" + option
	c.Args = append(c.Args, comp)
}

func (c *CmdVec) AddOption(option, value string) {
	c.Args = append(c.Args, "--"+option, value)
}

func (c *CmdVec) AddString(option string) {
	c.Args = append(c.Args, option)
}

type Config struct {
	Cellblocks []Cellblock `yaml:"cellblocks"`
}

func processPorts(portMappings []PortMapping, cmdLine *CmdVec) {
	for _, port := range portMappings {
		arg := ""
		if port.Public {
			arg = fmt.Sprintf("%s:%s:public", port.HostPort,
				port.ContainerPort)
		} else {
			arg = fmt.Sprintf("%s:%s", port.HostPort,
				port.ContainerPort)
		}
		cmdLine.AddOption("port", arg)
	}
}

func processVolumes(vols []Volume, cmdLine *CmdVec) {
	for _, vol := range vols {
		arg := fmt.Sprintf("%s:%s:%s:%s", vol.FsType, vol.Origin,
			vol.MountPoint, vol.Perms)
		cmdLine.AddOption("volume", arg)
	}
}

// validName matches the names and groups a manifest may use. They end up
// in the service key (GROUP/NAME), so they may not contain "/".
var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ServiceName returns the cellblock's name: its name: setting, or the
// image name without its tag if it has none.
func (cb Cellblock) ServiceName() string {
	if cb.Name != "" {
		return cb.Name
	}
	name, _, _ := strings.Cut(cb.Image, ":")
	return name
}

// Key returns the identity warden tracks the cellblock by: GROUP/NAME, or
// NAME for a cellblock that is in no group. It is unique across every
// manifest warden runs.
func (cb Cellblock) Key() string {
	if cb.Group == "" {
		return cb.ServiceName()
	}
	return cb.Group + "/" + cb.ServiceName()
}

// Service is a cellblock from the manifest, with the command that
// launches it.
type Service struct {
	Key   string
	Group string
	Name  string
	Cmd   CmdVec
}

func buildLaunchCmd(cb Cellblock, prog string, cellblockCount int) (CmdVec, error) {
	cmd := CmdVec{}
	cmd.SetProg(prog)
	cmd.AddString("launch")
	if cb.Image == "" {
		return cmd, fmt.Errorf("block number %d has no image\n", cellblockCount)
	}
	cmd.AddBool("no-attach")
	cmd.AddOption("name", cb.Image)
	if cb.Network != "" {
		cmd.AddOption("network", cb.Network)
	} else if len(cb.Ports) > 0 {
		return cmd, fmt.Errorf("block number %d has port mappings but no network, port mappings are not supported with host networking\n", cellblockCount)
	}
	if cb.Fdescfs {
		cmd.AddBool("fdescfs")
	}
	if cb.Procfs {
		cmd.AddBool("procfs")
	}
	if cb.Tmpfs {
		cmd.AddBool("tmpfs")
	}
	if cb.Sysvshm {
		cmd.AddBool("sysvshm")
	}
	if len(cb.Volumes) > 0 {
		processVolumes(cb.Volumes, &cmd)
	}
	if len(cb.Ports) > 0 {
		processPorts(cb.Ports, &cmd)
	}
	return cmd, nil
}

// Services checks the manifest and returns its cellblocks, in manifest
// order. Every cellblock needs a valid name and group, and no two may have
// the same key.
func Services(gcfg Config, prog string) ([]Service, error) {
	svcs := make([]Service, 0)
	if len(gcfg.Cellblocks) == 0 {
		return svcs, fmt.Errorf("no cellblocks defined in config")
	}
	seen := make(map[string]int)
	for k, cb := range gcfg.Cellblocks {
		cellblockCount := k + 1
		cmd, err := buildLaunchCmd(cb, prog, cellblockCount)
		if err != nil {
			return svcs, err
		}
		name := cb.ServiceName()
		if !validName.MatchString(name) {
			return svcs, fmt.Errorf("block number %d: invalid name %q", cellblockCount, name)
		}
		if cb.Group != "" && !validName.MatchString(cb.Group) {
			return svcs, fmt.Errorf("block number %d: invalid group %q", cellblockCount, cb.Group)
		}
		key := cb.Key()
		if prev, ok := seen[key]; ok {
			return svcs, fmt.Errorf("blocks number %d and %d are both %s: give them different names", prev, cellblockCount, key)
		}
		seen[key] = cellblockCount
		svcs = append(svcs, Service{
			Key:   key,
			Group: cb.Group,
			Name:  name,
			Cmd:   cmd,
		})
	}
	return svcs, nil
}

// ProcessManifest checks the manifest and returns the launch command for
// each cellblock, in manifest order.
func ProcessManifest(gcfg Config, prog string) ([]CmdVec, error) {
	cmdvec := make([]CmdVec, 0)
	svcs, err := Services(gcfg, prog)
	if err != nil {
		return cmdvec, err
	}
	for _, svc := range svcs {
		cmdvec = append(cmdvec, svc.Cmd)
	}
	return cmdvec, nil
}

// SelectServices returns the services a command applies to. An empty
// target means all of them. A target without a "/" names a group (or a
// cellblock that is in no group), and GROUP/NAME names one cellblock.
func SelectServices(svcs []Service, target string) ([]Service, error) {
	if target == "" {
		return svcs, nil
	}
	sel := make([]Service, 0)
	for _, svc := range svcs {
		if svc.Key == target || (svc.Group != "" && svc.Group == target) {
			sel = append(sel, svc)
		}
	}
	if len(sel) == 0 {
		return sel, fmt.Errorf("no cellblocks in the manifest match %q", target)
	}
	return sel, nil
}

func usage() {
	fmt.Fprintf(os.Stderr, "Usage: cblock_warden [OPTIONS] [start|stop|restart] [GROUP[/NAME]]\n\n")
	fmt.Fprintf(os.Stderr, "start launches the manifest's cellblocks that are not running. stop\n")
	fmt.Fprintf(os.Stderr, "stops them, last first. restart does both. GROUP or GROUP/NAME limits\n")
	fmt.Fprintf(os.Stderr, "the command to those cellblocks. The default is start, for all.\n\n")
	pflag.PrintDefaults()
}

func main() {
	cfg := CmdArgs{}
	cfg.Prefix = pflag.StringP("prefix", "P", "/usr/local", "installation path")
	cfg.ManifestPath = pflag.StringP("manifest-path", "p", "",
		"path to cellblock manifest (default PREFIX/etc/cellblocks.yaml)")
	cfg.StatePath = pflag.StringP("state-path", "s", DefaultStatePath,
		"file recording the cellblocks warden launched")
	cfg.StopTimeout = pflag.DurationP("stop-timeout", "t", 30*time.Second,
		"how long to wait for a cellblock to stop before killing it")
	cfg.DryRun = pflag.BoolP("dry-run", "n", false,
		"print the cblock launch commands instead of running them")
	pflag.Usage = usage

	pflag.Parse()
	command, target := "start", ""
	args := pflag.Args()
	if len(args) > 2 {
		usage()
		os.Exit(1)
	}
	if len(args) > 0 {
		command = args[0]
	}
	if len(args) > 1 {
		target = args[1]
	}
	// The default depends on --prefix, so set it after parsing.
	if *cfg.ManifestPath == "" {
		*cfg.ManifestPath = *cfg.Prefix + "/etc/cellblocks.yaml"
	}
	// The state file records which manifest launched each cellblock, so
	// use one spelling of the path.
	manifest, err := filepath.Abs(*cfg.ManifestPath)
	if err != nil {
		log.Fatalf("error resolving manifest path: %v", err)
	}
	cf, err := os.ReadFile(manifest)
	if err != nil {
		log.Fatalf("error reading YAML file: %v", err)
	}
	var gcfg Config
	if err := yaml.Unmarshal(cf, &gcfg); err != nil {
		log.Fatalf("error parsing cellblock manifest: %v\n", err)
	}
	prog := *cfg.Prefix + "/bin/cblock"
	all, err := Services(gcfg, prog)
	if err != nil {
		log.Fatalf("failed to process manifest: %s\n", err)
	}
	svcs, err := SelectServices(all, target)
	if err != nil {
		log.Fatalf("%s", err)
	}
	if *cfg.DryRun {
		if command != "start" {
			log.Fatalf("--dry-run only applies to start")
		}
		for _, svc := range svcs {
			fmt.Printf("%s\n", strings.Join(svc.Cmd.Args, " "))
		}
		return
	}
	w := NewWarden(&CblockRuntime{Prog: prog}, *cfg.StatePath)
	w.StopTimeout = *cfg.StopTimeout
	var failed int
	switch command {
	case "start":
		failed, err = w.Start(svcs, manifest)
	case "stop":
		failed, err = w.Stop(svcs, manifest)
	case "restart":
		failed, err = w.Restart(svcs, manifest)
	default:
		usage()
		os.Exit(1)
	}
	if err != nil {
		log.Fatalf("%s: %v", command, err)
	}
	if failed > 0 {
		log.Fatalf("%s: %d cellblock(s) failed", command, failed)
	}
}
