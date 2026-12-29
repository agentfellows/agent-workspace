package main

import (
	"context"
	"errors"
	"net/url"
	"os"
	"strings"

	"github.com/agentfellows/agent-workspace/internal/edge"
)

// edgeCmd runs a session's edge. It is started by the Docker sandbox provider
// inside the edge container, not by a person, and takes its settings from the
// environment. See docs/rfcs/0006-sandbox-network-policy.md.
func edgeCmd(ctx context.Context) error {
	gw, err := url.Parse(os.Getenv("AW_EDGE_GATEWAY"))
	if err != nil || gw.Host == "" {
		return errors.New("edge: AW_EDGE_GATEWAY must be the gateway's URL")
	}
	list := func(name string) (hosts []string) {
		for _, h := range strings.Split(os.Getenv(name), ",") {
			if h = strings.TrimSpace(h); h != "" {
				hosts = append(hosts, h)
			}
		}
		return hosts
	}
	policy, err := edge.NewPolicy(os.Getenv("AW_EDGE_EGRESS"), list("AW_EDGE_ALLOW"))
	if err != nil {
		return err
	}
	policy.Refuse = list("AW_EDGE_REFUSE")
	return edge.Run(ctx, edge.Config{Gateway: gw, Secret: os.Getenv("AW_EDGE_SECRET"), Policy: policy, Log: os.Stderr})
}
