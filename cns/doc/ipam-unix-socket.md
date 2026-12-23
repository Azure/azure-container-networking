# CNS IPAM Unix socket

On Linux, `EnableIPAMUnixSocket` moves the CNS IPAM routes from TCP to a Unix socket listener.
The setting defaults to `false`.
The default socket path is `/var/run/azure-cns/cns.sock`.
TCP continues to serve all non-IPAM routes.
If `EnableIPAMUnixSocket` is true, CNI configurations must set `cnsSocketPath` to the active socket path.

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
`azure-vnet` supports it from `v1.9.5`.
`azure-ipam` supports it from `v0.4.6` and `v0.5.2`.
`azure-ipam` versions `v0.5.0` and `v0.5.1` do not support it.
CNS must also generate the CNI conflist, because the conflist carries `cnsSocketPath` to the CNI.
CNS releases older than this variable ignore it and keep IPAM on TCP.
Do not set this variable on Windows. Windows CNS rejects the enabled setting and exits.

## Mutual TLS for IPAM

Mutual TLS (mTLS) authenticates both ends of the Unix socket.
It applies only to the four IPAM routes.
The IPAM listener does not use the DNC HTTPS settings, `UseMTLS`, Key Vault, or the DNC trust pool.
CNS reads these two environment variables at startup. Both default to `false`.

| `CNS_IPAM_GENERATE_MTLS_CERTS` | `CNS_IPAM_ENFORCE_MTLS` | Behavior |
| --- | --- | --- |
| `false` | `false` | CNS does not read or write IPAM certificates. |
| `true` | `false` | CNS prepares credentials. The transport and conflist stay unchanged. |
| `false` | `true` | CNS requires valid credentials for this boot or the external files below. CNS reads these files without changes. |
| `true` | `true` | CNS prepares credentials and requires mTLS. |

For direct IPAM, install an `azure-vnet` binary that reads `cnsIPAMMTLS` before you enable enforcement.
If Cilium delegates IPAM to `azure-ipam`, keep `CNS_IPAM_ENFORCE_MTLS` off.
The current `azure-ipam` plugin does not read `cnsIPAMMTLS`. Its ADD and DEL requests cannot use the secure socket.
Delegated enforcement requires a later `azure-ipam` update that uses the mTLS client from a CNS release.
Certificate generation alone does not require a plugin update.

Enable the Linux Unix socket and CNS conflist generation.
Mount `/var/run/azure-cns` at the same path on the host and in CNS.
If a prerequisite or certificate fails, enforcement stops startup.
CNS does not switch to plaintext or TCP.

CNS rejects invalid flags, an invalid active server name, or generation with external paths.
If generation alone fails with a valid configuration, CNS logs a warning and continues.
If enforcement is on, CNS stops startup when it cannot prepare valid credentials.

CNS creates a node-local certificate authority (CA) for each boot and discards its private key.
It stores `ca.pem`, `server.pem`, `client.pem`, and `boot-id` in `/var/run/azure-cns/mtls`.
Root owns the directory (`0700`) and files (`0600`).
The certificates expire at `9999-12-31T23:59:59Z`.
CNS reuses valid credentials for the current boot and DNS name.
With generation on, CNS replaces missing, corrupt, expired, or mismatched credentials, even during the same boot.
It prepares and validates the entire set before it replaces the directory in one atomic operation.
CNS does not replace credentials after a read error.
It rejects unsafe owners or permissions, links, and unexpected entries.
Without generation, CNS never repairs the set or replaces credentials from a previous boot.

To supply external files, disable generation and set `IPAMTLS` in the CNS JSON configuration:

```json
{
  "IPAMTLS": {
    "TLSCertificatePath": "/etc/azure-cns/ipam/server.pem",
    "TLSClientCertificatePath": "/etc/azure-cns/ipam/client.pem",
    "TLSCAFilePath": "/etc/azure-cns/ipam/ca.pem",
    "ServerName": "cns-ipam.local"
  }
}
```

Specify all three absolute paths. `ServerName` defaults to `cns-ipam.local`.
Use a separate CA bundle in PEM format.
Each endpoint PEM must contain the leaf certificate, any intermediate certificates, and its matching private key.
Use different keys for `serverAuth` and `clientAuth`. The server certificate must cover the DNS name.
CNS accepts only the configured client key after it verifies the chain.
Restrict private key access to root. Restart CNS after you replace external files.

With enforcement, CNS writes these fields to the IPAM consumer in the conflist:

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

Make the client and CA files available at the same paths on the host and in CNS.
`azure-vnet` uses HTTPS over the Unix socket without a proxy.
The client rejects HTTP redirects to or from IPAM routes on the socket.
An authenticated HTTP 404 on a plural route lets the plugin use the singular route over the same secure socket.
The plugin does not switch routes or transports after a TLS failure.

Each `azure-vnet` command reads the credentials once, after its first successful socket connection.
If CNS drops an ADD response, the client still attempts to release the IPs with the same credentials.
With mTLS, only a failed socket connection can defer DEL.
If deferred deletion is on, the plugin must write the request to `/var/run/azure-vnet/deleteIDs`.
If the directory is missing or the write fails, DEL returns an error.
Credential errors, TLS failures, and timeouts after a write also return errors without an automatic retry.
The CNS watcher uses the same socket and reuses the credentials that CNS validated at startup.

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
