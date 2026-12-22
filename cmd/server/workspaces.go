package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"

	"github.com/AniruthKarthik/llm-orchestrator/internal/config"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
)

type service struct {
	handler  http.Handler
	runtimes []*workspaceRuntime
	once     sync.Once
	err      error
}

func (s *service) beginShutdown() {
	for _, r := range s.runtimes {
		r.srv.BeginShutdown()
	}
}
func (s *service) close(ctx context.Context) error {
	s.once.Do(func() {
		s.beginShutdown()
		for _, r := range s.runtimes {
			s.err = errors.Join(s.err, r.close(ctx))
		}
	})
	return s.err
}

func openService(cfg *config.Config) (svc *service, err error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	specs, err := cfg.Workspaces()
	if err != nil {
		return nil, err
	}
	shared := os.Getenv("WORKSPACES_JSON") != ""
	if !shared {
		config.RegisterProviders(secrets.NewEnvSecretManager())
	}
	svc = &service{}
	defer func() {
		if err != nil {
			_ = svc.close(context.Background())
		}
	}()
	hosts := map[string]http.Handler{}
	for _, spec := range specs {
		rt, err := openRuntime(cfg, spec, shared)
		if err != nil {
			return svc, err
		}
		svc.runtimes = append(svc.runtimes, rt)
		if !shared {
			svc.handler = rt.handler
			return svc, nil
		}
		u, _ := url.Parse(spec.Origin)
		hosts[strings.ToLower(u.Host)] = rt.handler
	}
	svc.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h, ok := hosts[strings.ToLower(r.Host)]; ok {
			h.ServeHTTP(w, r)
			return
		}
		// Container probes have no public tenant host. Only readiness is exposed.
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if (host == "localhost" || net.ParseIP(host).IsLoopback()) && r.Method == http.MethodGet && (r.URL.Path == "/api/v1/health" || r.URL.Path == "/api/v1/ready") {
			if r.URL.Path == "/api/v1/ready" {
				for _, rt := range svc.runtimes {
					if rt.srv.Readiness(r.Context()) != nil {
						http.Error(w, "workspace storage unavailable", http.StatusServiceUnavailable)
						return
					}
				}
			}
			svc.runtimes[0].handler.ServeHTTP(w, r)
			return
		}
		http.Error(w, "unknown workspace host", http.StatusMisdirectedRequest)
	})
	return svc, nil
}

// activate is called only after all runtimes are configured and the listener is bound.
func (s *service) activate() (err error) {
	var starts, discards []func()
	defer func() {
		if err != nil {
			for _, discard := range discards {
				discard()
			}
		}
	}()
	for _, rt := range s.runtimes {
		start, discard, err := rt.prepareRecovery()
		if err != nil {
			return err
		}
		starts = append(starts, start)
		discards = append(discards, discard)
	}
	for _, start := range starts {
		start()
	}
	for _, rt := range s.runtimes {
		rt.sup.Start()
	}
	return nil
}
