# TLS Bind Address

`TLSBindAddress` optionally selects the HTTPS listener's local host or IP address
independently of the legacy HTTP listener. Supply a host only, without a scheme,
port, or IPv6 brackets. `TLSPort` continues to select the HTTPS port. For example,
use `10.0.0.4` for IPv4 or `::1` for IPv6.

When omitted or empty, HTTPS uses the HTTP listener's host, preserving existing
behavior. Setting `TLSBindAddress` alone does not enable HTTPS; `UseHTTPS`,
`TLSPort`, and the existing certificate settings are still required. Certificate
verification and mTLS settings are unchanged.

## Local HTTP and Remote HTTPS

To keep the full legacy API available to local CNI clients over HTTP, start CNS
with the following HTTP listener URL:

```sh
azure-cns -c tcp://127.0.0.1:10090
```

In the CNS JSON configuration, set HTTPS to bind to an address assigned to the
node, using the existing certificate configuration:

```json
{
  "UseHTTPS": true,
  "TLSBindAddress": "10.0.0.4",
  "TLSPort": "10091",
  "TLSCertificatePath": "/etc/cns/server.pem"
}
```

The explicit `-c` option also disables the separate local Echo API server. Both
legacy HTTP and HTTPS retain the full API route set. HTTP and HTTPS can use the
same numeric port only when their bound addresses do not overlap; a wildcard
address can conflict with a loopback listener on the same port.

The health and metrics server is separate and is not affected by
`TLSBindAddress`. Restrict it separately with `MetricsBindAddress` when needed,
accounting for any remote health probes or metrics scrapers.