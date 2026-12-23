# CNS IPAM Unix socket

On Linux, `EnableIPAMUnixSocket` moves the CNS IPAM routes from TCP to a Unix socket listener.
The setting defaults to `false`.
The socket path is `/var/run/azure-cns/cns.sock`.
TCP continues to serve all non-IPAM routes.
Without mutual TLS (mTLS), CNI configurations use `cnsSocketPath` set to `/var/run/azure-cns/cns.sock`.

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

## Mutual TLS for IPAM

With mTLS, CNS and CNI each authenticate the other endpoint with a certificate.
These two environment variables default to `false`.
CNS reads them at startup and rejects empty or invalid values.

| `CNS_IPAM_GENERATE_MTLS_CERTS` | `CNS_IPAM_ENFORCE_MTLS` | CNS behavior |
| --- | --- | --- |
| `false` | `false` | CNS does not read or write IPAM credentials. |
| `true` | `false` | CNS prepares credentials without changing the listener or conflist. If preparation fails, CNS logs a warning and continues. |
| `false` | `true` | CNS requires credentials from this boot or external files. |
| `true` | `true` | CNS prepares credentials and requires mTLS. |

Before enforcement, install an `azure-vnet` binary that reads `cnsIPAMMTLS`.
Enable the Linux Unix socket and CNS conflist generation.
If either prerequisite or a required credential is missing, CNS stops.
The IPAM flags do not change DNC HTTPS, `UseMTLS`, Key Vault, or DNC trust.

If Cilium delegates IPAM to `azure-ipam`, keep enforcement disabled.
CNS can write `cnsIPAMMTLS` to the Cilium conflist, but the current `azure-ipam` does not read it.
Delegated enforcement requires a later `azure-ipam` update that uses the shared client from a CNS release.
Until then, enforcement prevents delegated ADD and DEL requests from reaching CNS.

CNS creates a local certificate authority (CA) for each Linux boot.
CNS issues separate server and client certificates and discards the CA key.
All three certificates expire at `9999-12-31T23:59:59Z`.
CNS publishes `ca.pem`, `server.pem`, `client.pem`, and `boot-id` together under `/var/run/azure-cns/mtls`.
Root owns the directory (mode `0700`) and the files (mode `0600`).
CNS reuses valid credentials on restart and replaces them after a reboot only when generation is enabled.

To supply credentials, disable generation and add `IPAMTLS` to the CNS JSON configuration:

```json
{
  "IPAMTLS": {
    "TLSCertificatePath": "/etc/cns/ipam/server.pem",
    "TLSClientCertificatePath": "/etc/cns/ipam/client.pem",
    "TLSCAFilePath": "/etc/cns/ipam/ca.pem",
    "ServerName": "cns-ipam.local"
  }
}
```

Use all three absolute paths.
Put each certificate chain and its private key in one PEM file.
Use separate keys with `serverAuth` and `clientAuth` roles.
Put the CA certificates in a separate PEM file.
The server certificate must cover the DNS name in `ServerName`, which defaults to `cns-ipam.local`.
CNS accepts only the configured client public key after it authenticates the certificate chain.

Mount the client and CA files at the same absolute paths in CNS and on the host.
Restrict access to the private keys to root.
CNS never changes external files.
After you replace credentials, restart CNS.

During enforcement, CNS writes these fields to the IPAM plugin entry in the conflist.
This example uses the generated credentials:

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

`azure-vnet` and the CNS watcher for deferred deletes use HTTPS over this socket.
They do not retry requests on the plain socket or TCP.
If `azure-vnet` cannot connect to CNS, it can still defer DEL.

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
`azure-vnet` supports it from `v1.9.5`.
`azure-ipam` supports it from `v0.4.6` and `v0.5.2`.
`azure-ipam` versions `v0.5.0` and `v0.5.1` do not support it.
CNS must also generate the CNI conflist, because the conflist carries `cnsSocketPath` to the CNI.
CNS releases older than this variable ignore it and keep IPAM on TCP.
Do not set this variable on Windows. Windows CNS rejects the enabled setting and exits.

## Transitions

When a node switches from TCP to UDS, the old conflist stays on disk until CNS writes the new conflist.
During that interval, CNI requests use TCP and fail with HTTP 404.
The kubelet retries failed ADD and DEL operations.
When a node switches from UDS to TCP, the CNI can find no socket until CNS writes the new conflist.
In that case, the CNI defers DEL operations and CNS completes them over TCP.

## E2E coverage

The Azure CNI overlay and Cilium overlay pipelines create pods while CNS uses TCP.
They then enable UDS through the pod variable and check the following on each Linux node:

- The socket exists with mode `0600`.
- The conflist contains the socket path.
- TCP returns HTTP 404 for IPAM requests.
- The socket accepts IPAM requests.

The pipelines delete the pods that the CNI created over TCP, create new pods, and check the IP state.
After the node restart, the pipelines repeat the socket checks.
The restart recreates `/var/run/azure-cns` with mode `0755`, so it also tests a cold start.
The pipelines run these steps only when the CNS and CNI installer images come from the source build.
If a run overrides either image with a release, the pipeline tests TCP only, because the release can lack UDS support.

The `cns_ipam_requests_total{route,transport}` counter distinguishes TCP requests from Unix requests.
See [CNS metrics](examples/metrics/README.md) for the query.
