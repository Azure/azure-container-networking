# CNS IPAM Unix socket

On Linux, `EnableIPAMUnixSocket` moves the CNS IPAM routes from TCP to a Unix socket listener.
The setting defaults to `false`.
The default socket path is `/var/run/azure-cns/cns.sock`.
TCP continues to serve all non-IPAM routes.
If `EnableIPAMUnixSocket` is true, the CNI `cnsSocketPath` must match the CNS socket path.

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
`azure-vnet` supports it from `v1.9.5`, and on `v1.8` and `v1.7` from the first release on each branch that includes the Unix socket client.
`azure-ipam` supports it from `v0.4.6` and `v0.5.2`.
`azure-ipam` versions `v0.5.0` and `v0.5.1` do not support it.
`azure-ipam` releases are cut from master.
CNS must also generate the CNI conflist, because the conflist carries `cnsSocketPath` to the CNI.
CNS releases older than this variable ignore it and keep IPAM on TCP.
Do not set this variable on Windows. Windows CNS rejects the enabled setting and exits.

## Mutual TLS on Linux

Mutual TLS (mTLS) authenticates both CNS and the CNI.
It applies only to the four IPAM routes on the Unix socket.
It does not use the DNC HTTPS configuration, `UseMTLS`, Key Vault, or system trust.
Both environment variables default to `false`. CNS reads them at startup.

| `CNS_IPAM_GENERATE_MTLS_CERTS` | `CNS_IPAM_ENFORCE_MTLS` | CNS behavior |
| --- | --- | --- |
| `false` | `false` | CNS does not read or write IPAM credentials. |
| `true` | `false` | CNS prepares credentials. If preparation fails, CNS logs the error and continues. The transport and conflist do not change. |
| `false` | `true` | CNS requires valid credentials for this boot or external files. |
| `true` | `true` | CNS prepares credentials before it requires mTLS. |

Before enforcement, enable the Linux Unix socket and CNS conflist generation.
Use CNI binaries that support `cnsIPAMMTLS`. Unix socket support alone does not suffice.
`azure-vnet` uses the shared CNS client for ADD and DEL.

If the CNI delegates IPAM to `azure-ipam`, keep enforcement off.
Delegated enforcement requires a later `azure-ipam` update that uses the client from a CNS release with mTLS support.
The Cilium conflist includes the mTLS fields, but the current plugin cannot use them.

Mount `/var/run/azure-cns` at the same path in CNS and on the host.
CNS creates a local certificate authority (CA) once per boot and discards its private key.
It publishes `ca.pem`, `client.pem`, `server.pem`, and `boot-id` together in `/var/run/azure-cns/mtls`.
Only root can access the directory (`0700`) and files (`0600`).
The certificates expire at `9999-12-31T23:59:59Z`. CNS reuses valid files on restart.
After a reboot, enable generation to prepare a new set before enforcement.

With enforcement, CNS stops if it cannot prepare or load valid credentials.
CNS writes these fields to the first plugin in the conflist:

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

The CNI never retries an mTLS request over plaintext or TCP.
If the socket is unavailable, the CNI can defer DEL. The CNS watcher uses the same transport for deferred requests.

## External certificates

To supply certificates, disable generation and set all three absolute paths in the CNS configuration.
Make the client and CA files available at the same paths on the host and in CNS.
Limit access to the private keys to root. CNS never changes these files.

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

Each endpoint file must contain its PEM certificate chain, leaf first, and its matching private key.
Use distinct keys and separate `serverAuth` and `clientAuth` certificates.
The CA file must contain only PEM CA certificates.
The server certificate must cover `ServerName`, which defaults to `cns-ipam.local`.
CNS requires a valid client chain and the configured client public key.
After replacing external files, restart CNS.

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
