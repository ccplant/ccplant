# Linux native HTTPS egress

With Linux process isolation enabled, repeat `--isolation-https-host api.github.com`
for each host or set `"isolation_https_hosts": ["api.github.com"]` in the manager config.
Leave the administrator host list empty to disable egress. Supply exact ASCII
DNS names such as `api.github.com`, without schemes, ports, trailing dots,
wildcards or IP literals. Each destination needs its own entry. Mount a
public CA bundle in the stage and pass the loopback HTTPS_PROXY to children.
Clients must support HTTP CONNECT and verify the server certificate.

The proxy carries CONNECT traffic over the existing private HTTP/2 connection.
The manager checks the host and port 443, resolves an absolute DNS name,
rejects the whole answer if any address is private, special-use or assigned
to a manager interface, and dials the first checked IP directly. It does
not follow redirects, consult proxy settings or attach host credentials.
A new CONNECT for a redirect must pass the same checks. The manager allows
32 concurrent tunnels globally and 8 per session, with 15 seconds for setup and 30 minutes for transfer.

Only allow trusted HTTPS endpoints. The manager checks the initial TLS
ClientHello for matching SNI and permits absent ALPN or HTTP/1.1 and h2.
It cannot verify encrypted HTTP authorities, paths, upgrades or payloads.
Avoid shared frontends that permit domain fronting and endpoints that relay
traffic. Keep internal services and management addresses behind network
egress controls, including any private routes using public address space.
