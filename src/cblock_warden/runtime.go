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
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

// Runtime is what warden needs from the container layer. CblockRuntime
// runs the cblock client; the tests use a fake.
type Runtime interface {
	// Launch runs a launch command and returns the new instance's ID.
	Launch(args []string) (string, error)
	// Running returns the IDs of the instances cblockd is running.
	Running() (map[string]bool, error)
	// Signal asks an instance to stop, or kills it.
	Signal(id string, kill bool) error
}

// CblockRuntime drives cblockd through the cblock client.
type CblockRuntime struct {
	Prog string
}

// Instance IDs are 10 hex digits (see gen_sha256_instance_id()).
var instanceID = regexp.MustCompile(`^[0-9a-f]{10}$`)

var launchedLine = regexp.MustCompile(`container launched: instance: ([0-9a-f]{10})\b`)

// ParseLaunchID finds the instance ID in the output of cblock launch.
func ParseLaunchID(out string) (string, error) {
	m := launchedLine.FindStringSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("no instance ID in cblock launch output")
	}
	return m[1], nil
}

// ParseInstances returns the instance IDs in the output of
// cblock instances -q: the first field of each line.
func ParseInstances(out string) map[string]bool {
	ids := make(map[string]bool)
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && instanceID.MatchString(fields[0]) {
			ids[fields[0]] = true
		}
	}
	return ids
}

func (r *CblockRuntime) Launch(args []string) (string, error) {
	var out bytes.Buffer

	c := exec.Command(args[0], args[1:]...)
	c.Stdout = io.MultiWriter(os.Stdout, &out)
	c.Stderr = os.Stderr
	if err := c.Run(); err != nil {
		return "", err
	}
	return ParseLaunchID(out.String())
}

func (r *CblockRuntime) Running() (map[string]bool, error) {
	out, err := exec.Command(r.Prog, "instances", "-q").Output()
	if err != nil {
		return nil, fmt.Errorf("cblock instances: %w", err)
	}
	return ParseInstances(string(out)), nil
}

func (r *CblockRuntime) Signal(id string, kill bool) error {
	op := "--stop"
	if kill {
		op = "--kill"
	}
	c := exec.Command(r.Prog, "instances", op, id)
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	return c.Run()
}
