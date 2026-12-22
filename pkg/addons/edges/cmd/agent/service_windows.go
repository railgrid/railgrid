//go:build windows

/*
Copyright 2026 The Railgrid Authors.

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
	"context"

	"golang.org/x/sys/windows/svc"

	"github.com/railgrid/railgrid/pkg/addons/edges/agent"
)

const serviceName = "railgrid-agent"

func runWithServiceSupport(ctx context.Context, opts agent.Options) error {
	isService, err := svc.IsWindowsService()
	if err != nil {
		return err
	}
	if !isService {
		return agent.Run(ctx, opts)
	}
	h := &windowsService{parentCtx: ctx, opts: opts}
	if err := svc.Run(serviceName, h); err != nil {
		return err
	}
	return h.runErr
}

type windowsService struct {
	parentCtx context.Context
	opts      agent.Options
	runErr    error
}

func (s *windowsService) Execute(_ []string, r <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}

	svcCtx, cancel := context.WithCancel(s.parentCtx)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- agent.Run(svcCtx, s.opts)
	}()

	const accepted = svc.AcceptStop | svc.AcceptShutdown
	status <- svc.Status{State: svc.Running, Accepts: accepted}

	for {
		select {
		case err := <-done:
			s.runErr = err
			status <- svc.Status{State: svc.StopPending}
			if err != nil {
				return false, 1
			}
			return false, 0
		case req := <-r:
			switch req.Cmd {
			case svc.Interrogate:
				status <- req.CurrentStatus
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				cancel()
				s.runErr = <-done
				if s.runErr != nil {
					return false, 1
				}
				return false, 0
			}
		}
	}
}
