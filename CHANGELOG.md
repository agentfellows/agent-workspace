# Changes

What changed for people who use Agent Workspace or its SDKs. `aw` and the SDKs have the same version number. Below 1.0, a new middle number (0.1 to 0.2) may change how something works, and this page says what to do.

## Next

- **Ready-made sandbox images.** A released `aw` gets the images it needs by itself, the first time a session uses them. `make image` is only for a build from source. Claude Code is not open source, and Anthropic sets conditions on a product that preinstalls it. So we do not publish it: `aw` installs it from npm on your machine, as Anthropic publishes it, once for each version of `aw`.
- **`AW_IMAGE_REGISTRY`** names another place to get the images from, such as your company's copy.
- **The Claude Code image** now installs one fixed version, 2.1.358, as the images of the other agents do. Before, each build took the newest.

## 0.1.0, 2026-12-29

The first release.

- **`aw`** runs AI coding agents in sandboxes under your limits: on one machine, as a service, or as a fleet.
- **SDKs** for TypeScript (`@agentfellows/agent-workspace`), Python (`agentfellows-workspace`) and Go (`sdk/go`).
- **If you used the Python SDK from a copy of this repository:** import `agentfellows_workspace` instead of `agent_workspace`.
