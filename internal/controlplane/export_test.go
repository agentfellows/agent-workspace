package controlplane

import "github.com/agentfellows/agent-workspace/internal/apihttp"

// Fingerprint is exported to the tests, which need it to stand for a request
// whose key was reserved by a process that then stopped.
var Fingerprint = apihttp.Fingerprint

// Addresses are those of the API, each with who may call it.
func (s *Server) Addresses() []apihttp.Address { return s.api.Addresses() }
