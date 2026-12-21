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
	"strings"
	"time"
)

// Warden launches and stops the services in a manifest. It records the
// instance it launched for each service key in a state file shared by
// every manifest, and only launches a key that has no running instance,
// so running it again, or with another manifest that defines the same
// key, does not launch a second copy.
type Warden struct {
	Runtime      Runtime
	StatePath    string
	StopTimeout  time.Duration
	PollInterval time.Duration
	Log          *log.Logger
}

func NewWarden(rt Runtime, statePath string) *Warden {
	return &Warden{
		Runtime:      rt,
		StatePath:    statePath,
		StopTimeout:  30 * time.Second,
		PollInterval: 500 * time.Millisecond,
		Log:          log.New(os.Stderr, "cblock_warden: ", 0),
	}
}

// withState runs fn with the state file locked, read and pruned of the
// instances that are no longer running.
func (w *Warden) withState(fn func(sf *stateFile, running map[string]bool) (int, error)) (int, error) {
	sf, err := lockState(w.StatePath)
	if err != nil {
		return 0, err
	}
	defer sf.unlock()
	// Without the list of running instances every recorded one would
	// look dead and be launched again, so give up instead.
	running, err := w.Runtime.Running()
	if err != nil {
		return 0, err
	}
	sf.prune(running)
	return fn(sf, running)
}

// Start launches the services that are not running, in manifest order.
// A failed launch does not stop the others. It returns the number of
// launches that failed.
func (w *Warden) Start(svcs []Service, manifest string) (int, error) {
	return w.withState(func(sf *stateFile, running map[string]bool) (int, error) {
		return w.start(sf, svcs, manifest)
	})
}

// Stop stops the services, in reverse manifest order, so a service is
// stopped before the ones started ahead of it. It returns the number of
// services that would not stop.
func (w *Warden) Stop(svcs []Service, manifest string) (int, error) {
	return w.withState(func(sf *stateFile, running map[string]bool) (int, error) {
		return w.stop(sf, svcs, manifest)
	})
}

// Restart stops the services and starts them again from the manifest,
// holding the lock throughout so no other warden starts them in between.
func (w *Warden) Restart(svcs []Service, manifest string) (int, error) {
	return w.withState(func(sf *stateFile, running map[string]bool) (int, error) {
		failed, err := w.stop(sf, svcs, manifest)
		if err != nil {
			return failed, err
		}
		if failed > 0 {
			return failed, fmt.Errorf("not starting: %d cellblock(s) would not stop", failed)
		}
		return w.start(sf, svcs, manifest)
	})
}

func (w *Warden) start(sf *stateFile, svcs []Service, manifest string) (int, error) {
	failed := 0
	for _, svc := range svcs {
		// After prune, every recorded instance is running.
		if ent, ok := sf.State.Services[svc.Key]; ok {
			if ent.Manifest != manifest {
				w.Log.Printf("%s: also defined in %s, which launched the running instance %s; not launching it from %s",
					svc.Key, ent.Manifest, ent.ID, manifest)
			} else {
				w.Log.Printf("%s: already running as %s", svc.Key, ent.ID)
			}
			continue
		}
		id, err := w.Runtime.Launch(svc.Cmd.Args)
		if err != nil {
			w.Log.Printf("%s: launch failed: %s: %v", svc.Key,
				strings.Join(svc.Cmd.Args, " "), err)
			failed++
			continue
		}
		sf.State.Services[svc.Key] = StateEntry{ID: id, Manifest: manifest}
		// Save after every launch, so a warden that dies part way
		// through still leaves a record of what it launched.
		if err := sf.save(); err != nil {
			return failed, fmt.Errorf("%s launched as %s but not recorded: %w", svc.Key, id, err)
		}
		w.Log.Printf("%s: launched as %s", svc.Key, id)
	}
	return failed, nil
}

func (w *Warden) stop(sf *stateFile, svcs []Service, manifest string) (int, error) {
	failed := 0
	for k := len(svcs) - 1; k >= 0; k-- {
		svc := svcs[k]
		ent, ok := sf.State.Services[svc.Key]
		if !ok {
			continue
		}
		if ent.Manifest != manifest {
			w.Log.Printf("%s: stopping %s, launched from %s", svc.Key, ent.ID, ent.Manifest)
		}
		if !w.stopInstance(ent.ID) {
			w.Log.Printf("%s: %s would not stop", svc.Key, ent.ID)
			failed++
			continue
		}
		delete(sf.State.Services, svc.Key)
		if err := sf.save(); err != nil {
			return failed, err
		}
		w.Log.Printf("%s: stopped %s", svc.Key, ent.ID)
	}
	return failed, nil
}

// stopInstance asks the instance to stop and waits for it to exit,
// killing it if it is still running after StopTimeout. It reports whether
// the instance is gone.
func (w *Warden) stopInstance(id string) bool {
	for _, kill := range []bool{false, true} {
		if err := w.Runtime.Signal(id, kill); err != nil {
			w.Log.Printf("%s: signal failed: %v", id, err)
		}
		if w.waitGone(id) {
			return true
		}
	}
	return false
}

func (w *Warden) waitGone(id string) bool {
	deadline := time.Now().Add(w.StopTimeout)
	for {
		running, err := w.Runtime.Running()
		if err == nil && !running[id] {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(w.PollInterval)
	}
}
