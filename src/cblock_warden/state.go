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
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// DefaultStatePath is where warden records the cellblocks it launched.
// Cellblocks do not survive a reboot, so neither should the record.
const DefaultStatePath = "/var/run/cblock_warden.json"

// StateEntry records the instance warden launched for a service, and the
// manifest that defined it.
type StateEntry struct {
	ID       string `json:"id"`
	Manifest string `json:"manifest"`
}

// State maps each service key (GROUP/NAME) to the instance running it.
// One state file is shared by every manifest, which is what keeps a key
// from being launched twice by two manifests.
type State struct {
	Services map[string]StateEntry `json:"services"`
}

// stateFile is the state file, held under an exclusive lock.
type stateFile struct {
	path  string
	lock  *os.File
	State State
}

// lockState takes the warden lock and reads the state file. The lock is a
// separate file: the state file itself is replaced on every save, and a
// lock held on a file that has been renamed over protects nothing.
// Another warden blocks here until the holder calls unlock.
func lockState(path string) (*stateFile, error) {
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		lock.Close()
		return nil, fmt.Errorf("locking %s.lock: %w", path, err)
	}
	sf := &stateFile{path: path, lock: lock}
	sf.State.Services = make(map[string]StateEntry)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return sf, nil
	}
	if err != nil {
		sf.unlock()
		return nil, err
	}
	if err := json.Unmarshal(data, &sf.State); err != nil {
		sf.unlock()
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	if sf.State.Services == nil {
		sf.State.Services = make(map[string]StateEntry)
	}
	return sf, nil
}

// save writes the state file. It writes a temporary file and renames it,
// so a crash mid-write cannot leave a truncated state file behind.
func (sf *stateFile) save() error {
	data, err := json.MarshalIndent(&sf.State, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(sf.path), ".cblock_warden.*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(append(data, '\n'))
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		os.Remove(tmp.Name())
		return errors.Join(werr, cerr)
	}
	if err := os.Rename(tmp.Name(), sf.path); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

func (sf *stateFile) unlock() {
	_ = syscall.Flock(int(sf.lock.Fd()), syscall.LOCK_UN)
	sf.lock.Close()
}

// prune forgets the instances that are no longer running: they exited,
// were stopped by hand, or went away with a cblockd restart.
func (sf *stateFile) prune(running map[string]bool) {
	for key, ent := range sf.State.Services {
		if !running[ent.ID] {
			delete(sf.State.Services, key)
		}
	}
}
