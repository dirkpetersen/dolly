# TLS certificates

Both connections (to AD with `source`, and to the target with `target`) can use LDAPS or StartTLS. Dolly always verifies the server's certificate. A connection works in one of three ways:

- **System CAs**: the server's chain verifies against the system roots, with the host name. No setting is needed. This is the best case, and it is what a public CA gives you.
- **`ca_file`**: a PEM file with the CA (or chain) that signed the server's certificate. Dolly adds it to the system roots. Use it for a real private CA, such as an internal AD CA. Dolly then checks the chain, the expiry, and the host name as usual.
- **`tls_fingerprint`**: pin the server's own (leaf) certificate. Use it for a self-signed certificate, or for a CA you should not trust. A pin does not block a certificate that verifies against the system CAs (see below).

You cannot set `ca_file` and `tls_fingerprint` on the same side. This is a config error. Setting either on a target with a plaintext `ldap://` URL and `start_tls: false` is also a config error, because no TLS is used there.

## Automatic choice

`dolly config` and `dolly fetch-cert --source/--target` fetch each chain without credentials and choose by themselves, per side (the source with all its DCs together, and the target). They ask no trust question. The choice is shown in the summary or in the change list (`source TLS: ...`, `target TLS: ...`):

1. **Every chain verifies against the system CAs** (full verification with the host name, using the intermediate certificates the server sent): Dolly writes no `ca_file` and no `tls_fingerprint`, and removes existing ones on that side. It prints `the certificates verify against the system CAs: no ca_file and no tls_fingerprint (both removed)`.
2. **Else, every leaf verifies against the system CAs plus the CA (non-leaf) certificates the servers sent:** Dolly writes those CA certificates as PEM to `source-ca.pem` or `target-ca.pem` beside the config file (mode `0644`, atomic; an existing file of that name is replaced), sets `ca_file` to that name, and removes `tls_fingerprint`. With several DCs, their CA certificates are merged into one `source-ca.pem` without duplicates, and every DC must verify against it. A renewed server certificate from the same CA then needs no change. Limit: if a server sends only an intermediate CA and not the root, that intermediate becomes the trust anchor. When the issuing CA itself is replaced, run `dolly fetch-cert --source/--target` again, or put the root CA into `ca_file` or the system trust store.
3. **Else** (a self-signed leaf, no CA sent, a name the certificate does not list, an expired certificate, and so on): Dolly pins the leaf certificates (`tls_fingerprint`, one entry per URL, in the same order as `source.urls`), removes `ca_file`, and prints why. A new server certificate then needs `dolly fetch-cert --source/--target` again, unless it verifies against the system CAs (see below).

The wizard tests the binds with the fetched leaf pins in cases 2 and 3, because the CA file is not written yet. Dolly never accepts a certificate at run time that does not verify against a trusted CA (system roots or `ca_file`) or match a pin, because the bind password goes over that TLS session. Case 2 trusts the CA the server sent at setup time. That is the same trust on first use as a pin, so compare the printed chain and fingerprints with the server over another channel, as described below.

## Pins update themselves

In a real `dolly sync`, `adopt`, `unlock`, and `check`, when a server has `tls_fingerprint` and its leaf matches no pin, but the chain verifies against the system CAs (system roots only, with the host name), Dolly accepts the connection and updates the config file. It logs `dolly: <url>: certificate changed; it verifies against the system CAs, so tls_fingerprint was updated (new sha256:...)`. For the source, the pin at the same index as the URL in `source.urls` is replaced (if the two lists differ in length, the new fingerprint is added). For the target, the single pin is replaced. The edit keeps comments, key order, and the file mode, is atomic, and is validated by loading the config (restored on failure). If the write fails, that is only a warning (`dolly: warning: <url>: certificate changed; it verifies against the system CAs, so the run goes on, but updating tls_fingerprint in FILE failed: ...`) and the run goes on. In a real run the line goes to stderr (journald) and into the run's captured output, so it is in `cn=status` and in the mail. A changed pin is mailed whatever `notify.on` says (subject `<host> dolly sync: a server certificate changed`, reason `a pinned server certificate changed and tls_fingerprint was updated`), like a broken stale lock. The run itself is a success (exit `0`). With `--dry-run`, the connection is still accepted (so the dry run can read), but Dolly writes no file and sends no mail. It prints `dolly: warning: <url>: certificate changed; it verifies against the system CAs (new sha256:...). --dry-run writes nothing, so the next real run or dolly check updates tls_fingerprint`. Real `sync`, `adopt`, `unlock`, and `check` update the pin. A changed certificate that does not verify against the system CAs still fails: the error says the certificate matches no `tls_fingerprint` and does not verify against the system CAs, names the new fingerprint, and points to `dolly fetch-cert URL`. `dolly check` prints the same `tls_fingerprint was updated` line among its checks.

## See what the server sends: `dolly fetch-cert`

`dolly fetch-cert` connects without verifying the server and sends no credentials. It prints each certificate of the chain (subject, issuer, validity, SHA-256 fingerprint) and a line to paste into `dolly.yaml`:

```bash
dolly fetch-cert ldaps://dc01.example.edu            # port 636
dolly fetch-cert ldap://ldap.example.edu:389         # StartTLS
dolly fetch-cert ldaps://dc01.example.edu --out ~/.config/dolly/ad-ca.pem   # also save the chain as PEM, for ca_file
```

```text
Certificate chain sent by ldap://ldap.example.edu:389 (leaf first, not verified):

  [0] subject: CN=ldap.example.org,O=Example Inc.
      issuer:  CN=docker-light-baseimage
      valid:   2018-01-01T00:00:00Z to 2028-01-01T00:00:00Z
      sha256:  sha256:3A:9F:...:C2

  [1] subject: CN=docker-light-baseimage
      issuer:  CN=docker-light-baseimage
      valid:   2015-06-01T00:00:00Z to 2025-06-01T00:00:00Z EXPIRED
      sha256:  sha256:91:0B:...:7E

To pin the server's own certificate, set in dolly.yaml (instead of ca_file):
  tls_fingerprint: ["sha256:3A:9F:...:C2"]
```

`--out` writes the chain as PEM with mode `0644`. It never overwrites an existing file. This form of `dolly fetch-cert` reads no config file.

## Write the trust into the config

With `--source URL` (once per DC) and `--target URL`, `dolly fetch-cert` writes the config instead: `--source` replaces `source.urls` with exactly the given URLs (in that order), and `--target` sets `target.url` and `target.start_tls` (`true` for `ldap://`, which the fetch used StartTLS on, `false` for `ldaps://`). For each side, it chooses system CAs, `ca_file`, or pins as described above, and sets or removes `ca_file` and `tls_fingerprint` to match. The config is found as usual (`--config`, `./dolly.yaml`, `$XDG_CONFIG_HOME/dolly/dolly.yaml`). Dolly shows the changes (old and new URLs, the TLS decision per side, the new pins or CA file, `start_tls` changes) and asks `Write these changes to <path>? [y/N]`; this is a write confirmation, not a trust question. Without a terminal it needs `--yes`. It edits the YAML in place, so comments and the other keys stay (blank lines are not kept), writes the file atomically with mode `0600` (or the stricter original mode), and validates the result, restoring the original file if it is invalid. If any fetch fails, nothing is written. It never prints passwords.

```bash
dolly fetch-cert --source ldaps://dc01.example.edu --source ldaps://dc02.example.edu --target ldap://ldap.example.edu:389
```

!!! warning "Check the fingerprint"
    A fingerprint fetched over the network is only as trustworthy as that network. Compare it, and the CA in the chain, with the certificate on the server itself before you use it, for example with `openssl x509 -in /path/to/cert.pem -noout -fingerprint -sha256` on that server.

## By hand: trust a CA with `ca_file`

The automatic choice does this for you. To do it by hand, run `dolly fetch-cert URL --out FILE`, check that the CA in the chain is the one you expect, and point the config at the file:

```yaml
source:
  ca_file: ad-ca.pem   # resolved against the config file's directory if relative
```

or, for the target:

```yaml
target:
  ca_file: ldap-ca.pem
```

## By hand: pin the certificate with `tls_fingerprint`

`tls_fingerprint` is a list of SHA-256 fingerprints of the certificate's DER bytes. Write each as `sha256:AB:CD:...`, or as plain hex, with or without colons, in any case.

```yaml
source:
  tls_fingerprint:
    - "sha256:3A:9F:...:C2"   # dc01
    - "sha256:55:1C:...:08"   # dc02

target:
  tls_fingerprint: ["sha256:7D:42:...:19"]
```

- A leaf that matches one entry is accepted without CA, expiry, or host name checks, because the pin itself identifies the server.
- A leaf that matches no entry is accepted only if the chain verifies against the system roots with the host name. Then Dolly updates the pin.
- For a host name that a public CA can certify, a pin is no longer stronger than the system CAs.
- Each AD DC has its own certificate. List one entry per DC. Any DC may match any entry.
- When a certificate is renewed, add the new fingerprint before the change, and remove the old one after it. If the new certificate verifies against the system CAs, Dolly updates the pin by itself.
- A pin suits the demo certificate of the `osixia/openldap` image. Its CA has expired, and its CA private key is public, so you should not trust that CA.

## When a handshake fails

If certificate verification fails, in `dolly sync` and in `dolly check`, the error names the cause, the server's leaf fingerprint, and the `dolly fetch-cert URL` command to run. A pinned server whose certificate matches no pin and does not verify against the system CAs says so and prints the fingerprint it sent.

## `openssl` as an alternative

You can also use `openssl`:

```bash
openssl s_client -connect dc01.example.edu:636 -showcerts </dev/null 2>/dev/null \
  | awk '/BEGIN CERTIFICATE/,/END CERTIFICATE/' > ~/.config/dolly/ad-ca.pem
```

For StartTLS on port 389, add `-starttls ldap`. Show the fingerprint with:

```bash
openssl x509 -in ~/.config/dolly/ad-ca.pem -noout -subject -issuer -fingerprint -sha256
```

!!! warning "Never skip verification"
    Dolly never disables certificate verification. Without a pin, it checks the chain against the system roots plus `ca_file`. With a pin, it accepts the pinned leaf, or a chain that verifies against the system roots with the host name. There is no option to skip verification. If the handshake still fails, check the fingerprint and the file's contents. Do not look for a bypass.
