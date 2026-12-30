# Security

Use [GitHub private vulnerability reporting](https://github.com/maxfield-allison/pneumatube/security/advisories/new) to report a security problem. Include the Pneumatube version (`pneumatube version`), the runner and deployment mode, and a small example with invented data.

The dispatcher holds upstream credentials and enforces the tool policy. Give each upstream
only the credentials it needs. MCP endpoints beyond loopback require bearer tokens. Configure
a separate shared secret for the dispatcher and runner. Their stream is plaintext, so keep the
runner port reachable only from the dispatcher. The metrics listener has no authentication.
Keep it on loopback or restrict access over a private network. See the
[threat model](docs/threat-model.md) for runner isolation and deployment limits.
