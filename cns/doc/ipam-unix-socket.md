# CNS IPAM Unix socket

On Linux, `EnableIPAMUnixSocket` moves the CNS IPAM routes from TCP to a Unix socket listener.
The setting defaults to `false`.
The socket path is `/var/run/azure-cns/cns.sock`.
TCP continues to serve all non-IPAM routes.
If CNS uses the socket without mutual TLS (mTLS), set `cnsSocketPath` to `/var/run/azure-cns/cns.sock`.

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

On Linux, CNS and CNI can authenticate each other on the four IPAM routes.
The DNC HTTPS listener keeps its own `UseMTLS` setting, certificates, Key Vault configuration, and trust roots.
CNS reads these two environment variables at startup. Both default to `false`. CNS rejects empty or invalid values.

| `CNS_IPAM_GENERATE_MTLS_CERTS` | `CNS_IPAM_ENFORCE_MTLS` | CNS behavior |
| --- | --- | --- |
| `false` | `false` | CNS does not read or write IPAM certificates. |
| `true` | `false` | CNS prepares credentials without changing the transport or conflist. CNS logs a failure and continues. |
| `false` | `true` | CNS requires valid credentials from this boot or the external files below. |
| `true` | `true` | CNS prepares credentials and requires mTLS. |

If Cilium delegates IPAM to `azure-ipam`, keep enforcement off.
The current plugin does not read `cnsIPAMMTLS`. Delegated enforcement requires a later `azure-ipam` update that uses the shared client from a CNS release.
The generated Cilium conflist alone does not enable mTLS in the plugin.

Before enforcement, install a CNI binary that reads both `cnsSocketPath` and `cnsIPAMMTLS`.
Enable the Unix socket and CNS conflist generation.
Mount `/var/run/azure-cns` at the same path on the host and in CNS.
If a prerequisite or credential is missing, enforcement stops CNS startup.
CNS uses `/var/run/azure-cns/cns-mtls.sock` instead of `/var/run/azure-cns/cns.sock`.
`azure-vnet` and the CNS watcher for deferred deletes use HTTPS over that socket without a proxy.
They do not retry IPAM over HTTP or TCP.

CNS generates a local certificate authority (CA) and separate keys for the server and client.
CNS discards the CA key. The certificates expire at `9999-12-31T23:59:59Z`.
CNS publishes `ca.pem`, `server.pem`, `client.pem`, and `boot-id` together in `/var/run/azure-cns/mtls`.
Root owns the directory (mode `0700`) and the files (mode `0600`).
CNS validates and reuses the set on each restart during the same boot.
After a reboot, CNS needs generation to create a new set.

To supply credentials, disable generation and specify all three absolute paths in the CNS configuration:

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

Each endpoint PEM file must contain its certificate chain and matching private key.
Use separate keys with `serverAuth` for CNS and `clientAuth` for CNI.
The server certificate must cover `ServerName`, which defaults to `cns-ipam.local`.
CNS verifies the client chain and matches the client public key to the configured CNI key.
CNS does not modify or watch external files. Restart CNS after you replace them.

Make the client and CA files available at the same paths in CNS and on the host.
With enforcement, CNS includes these fields in the first plugin of the conflist:

```json
{
  "cnsSocketPath": "/var/run/azure-cns/cns-mtls.sock",
  "cnsIPAMMTLS": {
    "clientCertPath": "/etc/cns-ipam/client.pem",
    "caFilePath": "/etc/cns-ipam/ca.pem",
    "serverName": "cns-ipam.local"
  }
}
```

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
`azure-vnet` supports it from `v1.9.5`, and on `v1.8`, `v1.7`, and `v1.6` from the first release on each branch that includes the Unix socket client.
`azure-ipam` supports it from `v0.4.6` and `v0.5.2`.
`azure-ipam` versions `v0.5.0` and `v0.5.1` do not support it.
`azure-ipam` `v0.4` and `v0.5` releases are cut from master.
`azure-ipam` `v0.3` releases come from `release/v1.6`.
Plain Unix socket support for `v0.3` depends on [the separate backport](https://github.com/Azure/azure-container-networking/pull/5472).
The `azure-ipam` source on `release/v1.8` and `release/v1.7` does not support it.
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
