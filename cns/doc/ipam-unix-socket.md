# CNS IPAM Unix socket

On Linux, `EnableIPAMUnixSocket` moves the CNS IPAM routes from TCP to a Unix socket listener.
The setting defaults to `false`.
The socket path is `/var/run/azure-cns/cns.sock`.
TCP continues to serve all non-IPAM routes.
If CNS uses the plain Unix socket, CNI configurations must set `cnsSocketPath` to `/var/run/azure-cns/cns.sock`.

Before enabling the listener, provision `/var/run/azure-cns` as a root-owned directory without group or other write permission.
CNS accepts mode `0755`, which Kubernetes uses for `DirectoryOrCreate` host volumes.
CNS rejects a missing directory, a directory symlink, a different owner, or group or other write permission.
CNS does not create the directory or change its permissions.
CNS rejects existing files, symlinks, directories, and active sockets at the socket path.
CNS replaces a stale socket only when the connection attempt returns `ECONNREFUSED`.

The socket serves only `RequestIPConfig`, `RequestIPConfigs`, `ReleaseIPConfig`, and `ReleaseIPConfigs`.
CNS sets the socket mode to `0600` before accepting connections.
At shutdown, CNS closes the listener and deletes the socket.
Other platforms reject the enabled setting.

## Pod activation

The `CNS_IPAM_UNIX_SOCKET_ENABLED` environment variable overrides `EnableIPAMUnixSocket` for one CNS pod.
If the variable is absent, CNS uses the file setting.
CNS rejects an invalid or empty value.

Enable UDS through this variable in the pod specification, not through a shared ConfigMap.
Kubernetes updates a mounted ConfigMap in running pods.
If a CNS container in an old pod restarts, it reads the new file.
That pod can still have a CNI binary on the host that does not read `cnsSocketPath`.
The CNI then sends IPAM requests to TCP, and CNS rejects them.
A pod-specific variable activates UDS only in pods whose init container installed a compatible CNI binary.

The CNI binary must read `cnsSocketPath` before CNS enables UDS.
`azure-vnet` supports it from `v1.9.5`, and on `v1.8` from the first release that includes the Unix socket client.
`azure-ipam` supports it from `v0.4.6` and `v0.5.2`.
`azure-ipam` versions `v0.5.0` and `v0.5.1` do not support it.
`azure-ipam` releases are cut from master.
For delegated IPAM, install a plugin that supports the selected transport.
CNS must also generate the CNI conflist, because the conflist carries `cnsSocketPath` to the CNI.
CNS releases older than this variable ignore it and keep IPAM on TCP.
Do not set this variable on Windows. Windows CNS rejects the enabled setting and exits.

## Mutual TLS for IPAM

Mutual TLS (mTLS) authenticates both CNS and the CNI plugin.
It applies only to the four IPAM routes on Linux.
It does not change DNC HTTPS, `UseMTLS`, Key Vault, or the DNC trust pool.
CNS reads these pod variables at startup. Both default to `false`.

| `CNS_IPAM_GENERATE_MTLS_CERTS` | `CNS_IPAM_ENFORCE_MTLS` | Result |
| --- | --- | --- |
| `false` | `false` | CNS does not access IPAM certificates. |
| `true` | `false` | CNS prepares credentials. It reports generation errors but keeps the current transport and conflist. |
| `false` | `true` | CNS requires credentials from this boot or the external files below. |
| `true` | `true` | CNS prepares credentials and requires mTLS. |

Before enforcement, enable the Unix socket and CNS conflist generation.
Mount `/var/run/azure-cns` at the same path in CNS and on the host.
Before you enable enforcement, install a CNI plugin that reads `cnsIPAMMTLS`.
This change adds mTLS to `azure-vnet` and the shared CNS client.
For delegated IPAM, wait for an `azure-ipam` release that uses the new client from a CNS release.
Plain Unix socket support alone does not enable mTLS.

CNS creates a local certificate authority (CA) for each Linux boot.
It discards the CA key and publishes the following files together in the root-owned `0700` directory `/var/run/azure-cns/mtls`:

- `ca.pem` contains the CA certificate.
- `server.pem` contains the CNS certificate and private key.
- `client.pem` contains the CNI certificate and a different private key.
- `boot-id` identifies the Linux boot.

The files have mode `0600`. The certificates expire at `9999-12-31T23:59:59Z`.
CNS reuses valid credentials until the next boot. Only generation can replace them after a boot change.
If enforcement fails, CNS stops. It does not switch to a plain socket or TCP.
When CNS is down, the CNI can still defer DEL requests. The CNS watcher uses the same mTLS socket.

With enforcement, CNS sets these fields on the plugin that performs IPAM:

```json
{
  "cnsSocketPath": "/var/run/azure-cns/cns-mtls.sock",
  "cnsIPAMMTLS": {
    "clientCertPath": "/var/run/azure-cns/mtls/client.pem",
    "caFilePath": "/var/run/azure-cns/mtls/ca.pem",
    "serverName": "cns-ipam.local"
  }
}
```

## External credentials

To supply credentials, disable generation and set all three absolute paths in `cns_config.json`.
Make the client and CA files available at identical paths in CNS and on the host.
CNS only reads these files. Restart CNS after you replace them.

```json
{
  "IPAMTLS": {
    "TLSCertificatePath": "/etc/cns-ipam/server.pem",
    "TLSClientCertificatePath": "/etc/cns-ipam/client.pem",
    "TLSCAFilePath": "/etc/cns-ipam/ca.pem",
    "ServerName": "cns-ipam.local"
  }
}
```

Each endpoint file must contain its PEM certificate chain, leaf first, and its matching private key.
Use different keys and explicit `serverAuth` and `clientAuth` roles.
Both chains must be valid under the supplied CA bundle.
The server certificate must cover `ServerName`, which defaults to `cns-ipam.local`.
CNS also matches the authenticated client public key to the configured CNI key.

## Transitions

When a node switches from TCP to UDS, the old conflist stays on disk until CNS writes the new conflist.
During that interval, CNI requests use TCP and fail with HTTP 404.
The kubelet retries failed ADD and DEL operations.
When a node switches from UDS to TCP, the CNI can find no socket until CNS writes the new conflist.
In that case, the CNI defers DEL operations and CNS completes them over TCP.

## E2E coverage

The Azure CNI overlay pipeline creates pods while CNS uses TCP.
It then enables UDS through the pod variable and checks the following on each Linux node:

- The socket exists with mode `0600`.
- The conflist contains the socket path.
- TCP returns HTTP 404 for IPAM requests.
- The socket accepts IPAM requests.

The pipeline deletes the pods that the CNI created over TCP, creates new pods, and checks the IP state.
After the node restart, the pipeline repeats the socket checks.
The restart recreates `/var/run/azure-cns` with mode `0755`, so it also tests a cold start.
The pipeline runs these steps only when the CNS and CNI installer images come from the source build.
If a run overrides either image with a release, the pipeline tests TCP only, because the release can lack UDS support.

The `cns_ipam_requests_total{route,transport}` counter distinguishes TCP requests from Unix requests.
See [CNS metrics](examples/metrics/README.md) for the query.
