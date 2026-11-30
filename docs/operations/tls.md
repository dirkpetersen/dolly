# TLS certificates

Both connections (to AD with `source`, and to the target with `target`) can use LDAPS or StartTLS. Dolly always verifies the server's certificate. A connection works in one of three ways:

- **System CAs**: the server's chain verifies against the system roots, with the host name. No setting is needed. This is the best case, and it is what a public CA gives you.
- **`ca_file`**: a PEM file with the CA (or chain) that signed the server's certificate. Dolly adds it to the system roots. Use it for a real private CA, such as an internal AD CA. Dolly then checks the chain, the expiry, and the host name as usual.
- **`tls_fingerprint`**: pin the server's own (leaf) certificate. Use it for a self-signed certificate, or for a CA you should not trust. A pin does not block a certificate that verifies against the system CAs (see below).

You cannot set `ca_file` and `tls_fingerprint` on the same side. This is a config error. Setting either on a target with a plaintext `ldap://` URL and `start_tls: false` is also a config error, because no TLS is used there.

## Automatic choice

`dolly config` and `dolly fetch-cert --source/--target` fetch each chain without credentials and choose by themselves, per side (the source with all its DCs together, and the target). They ask no trust question. The choice is shown in the summary or in the change list (`source TLS: ...`, `target TLS: ...`):

1. **Every chain verifies against the system CAs** (full verification with the host name, using the intermediate certificates the server sent): Dolly writes no `ca_file` and no `tls_fingerprint`, and removes existing ones on that side. It prints `the certificates verify against the system CAs: no ca_file and no tls_fingerprint (both removed)`.
2. **Else, every leaf verifies against the system CAs plus the CA (non-leaf) certificates the servers sent:** Dolly writes those CA certificates as PEM to `source-ca.pem` or `target-ca.pem` beside the config file (mode `0644`, atomic; an existing file of that name is replaced), sets `ca_file` to that name, and removes `tls_fingerprint`. With several DCs, their CA certificates are merged into one `source-ca.pem` without duplicates, and every DC must verify against it. A renewed server certificate from the same CA then needs no change. If a server sends only an intermediate CA and not the root, Dolly follows the AIA `caIssuers` URL in the intermediate (`http://` or `https://`, DER or PEM, at most 64 KB) and adds the root it finds there, but only if it is a self-signed root (its own signature verifies) that signed the intermediate. Dolly never fetches an intermediate CA this way, because a signature proves only the key of the signer, not the rest of its certificate. `dolly fetch-cert` prints the subject and SHA-256 fingerprint of a root it found this way. Then a new intermediate CA from the same root also works without a change. If Dolly finds no root (no AIA URL, the URL can't be reached, or an AD `ldap:///` URL, which needs a bind), it says so, and the intermediate becomes the trust anchor for now. Each real run then tries again to add the root, also through AD's `ldap:///` URLs with the bind account, see [Pins switch to a CA file](#pins-switch-to-a-ca-file).
3. **Else** (a self-signed leaf, no CA sent, a name the certificate does not list, an expired certificate, and so on): Dolly pins the leaf certificates (`tls_fingerprint`, one entry per URL, in the same order as `source.urls`), removes `ca_file`, and prints why. A new server certificate then needs `dolly fetch-cert --source/--target` again, unless it verifies against the system CAs (see below).

The wizard tests the binds with the fetched leaf pins in cases 2 and 3, because the CA file is not written yet. Dolly never accepts a certificate at run time that does not verify against a trusted CA (system roots or `ca_file`) or match a pin, because the bind password goes over that TLS session. Case 2 trusts the CA the server sent at setup time. That is the same trust on first use as a pin, so compare the printed chain and fingerprints with the server over another channel, as described below.

## Pins update themselves

In a real `dolly sync`, `adopt`, `unlock`, and `check`, when a server has `tls_fingerprint` and its leaf matches no pin, but the chain verifies against the system CAs (system roots only, with the host name), Dolly accepts the connection and updates the config file. It logs `dolly: <url>: certificate changed; it verifies against the system CAs, so tls_fingerprint was updated (new sha256:...)`. For the source, the pin at the same index as the URL in `source.urls` is replaced (if the two lists differ in length, the new fingerprint is added). For the target, the single pin is replaced. The edit keeps comments, key order, and the file mode, is atomic, and is validated by loading the config (restored on failure). If the write fails, that is only a warning (`dolly: warning: <url>: certificate changed; it verifies against the system CAs, so the run goes on, but updating tls_fingerprint in FILE failed: ...`) and the run goes on. In a real run the line goes to stderr (journald) and into the run's captured output, so it is in `cn=status` and in the mail. A changed pin is mailed whatever `notify.on` says (subject `<host> dolly sync: a server certificate changed`, reason `the TLS settings in the config were updated (a changed pinned certificate, or tls_fingerprint switched to ca_file)`), like a broken stale lock. The run itself is a success (exit `0`). With `--dry-run`, the connection is still accepted (so the dry run can read), but Dolly writes no file and sends no mail. It prints `dolly: warning: <url>: certificate changed; it verifies against the system CAs (new sha256:...). --dry-run writes nothing, so the next real run or dolly check updates tls_fingerprint`. Real `sync`, `adopt`, `unlock`, and `check` update the pin. A changed certificate that does not verify against the system CAs still fails: the error says the certificate matches no `tls_fingerprint` and does not verify against the system CAs, names the new fingerprint, and points to `dolly fetch-cert URL`. `dolly check` prints the same `tls_fingerprint was updated` line among its checks.

## Pins switch to a CA file

Real `sync`, `adopt`, `unlock`, and `check` do this, a real `sync` or `adopt` only after it succeeded, when a side has `tls_fingerprint`, a leaf matches a pin, and the server also sends CA certificates that the leaf verifies against (with the host name) while the system CAs do not verify it, for example AD domain controllers with an internal AD CA. A real `sync` or `adopt` does it at the end, before it writes `cn=status` (not with `--only-groups`). Dolly trusts only certificates that it can authenticate:

1. It connects again to every URL of that side (no credentials) with a full TLS handshake that the pins must accept, so each server proves that it holds the private key of its pinned leaf. Each leaf must match a pin. If a URL can't be reached or its leaf matches no pin, nothing changes. Dolly logs `dolly: <side>: tls_fingerprint kept, the switch to ca_file failed (the next run tries again): ...`, and the next run tries again.
2. It takes the CA certificates that the servers sent and completes the chain to a self-signed root through the AIA `caIssuers` URLs: `http://` and `https://`, and also the `ldap:///` URLs that AD Certificate Services writes, which Dolly reads with the bind account of that side. Dolly uses a fetched certificate only if it is a self-signed root that signed the certificate below it.
3. Every leaf must verify against the result, with its host name. Then Dolly writes `source-ca.pem` or `target-ca.pem` beside the config (mode `0644`), sets `ca_file`, and removes `tls_fingerprint`. The edit keeps comments, is atomic, and is validated (both files are restored on failure).

Dolly then logs `dolly: warning: source: switched from tls_fingerprint to ca_file source-ca.pem (CA: <names>); renewed server certificates from this CA now work without a change`. If it found no root, the line also says that the file holds only the CA certificates that the servers sent, and the next runs try again (see below). In a real run the line goes into `cn=status` and the mail, which Dolly sends whatever `notify.on` says (subject `<host> dolly sync: TLS trust changed`). This happens one time only, because after the switch the side has no pins. A failed switch never fails the run. With `--dry-run`, Dolly writes nothing and prints `dolly: <url>: the server sent the CA certificates its certificate verifies against; the next real run or dolly check switches this side from tls_fingerprint to ca_file (--dry-run writes nothing)`.

A `source-ca.pem` or `target-ca.pem` that Dolly wrote beside the config (by `dolly fetch-cert`, `dolly config`, or the switch above) and that does not end in a self-signed root is completed the same way. Each real `sync`, `adopt`, `unlock`, and `check` (not `--dry-run`, not `--only-groups`) follows the AIA `caIssuers` URLs with the same rules (a self-signed root, its subject is the issuer, it signed the certificate below it, 64 KB). On success Dolly adds the root to the file (atomic, mode `0644`) and logs `dolly: warning: <side>: added the root CA <name> to ca_file <file> (it signed the CA certificate there); a new intermediate CA from this root now works without a change`. This is mailed one time, as above. After that the file ends in a root, so later runs do nothing and fetch nothing. A failure never fails the run. Because it would repeat on every scheduled run, Dolly shows the reason (`dolly: <side>: the ca_file has no root CA, and finding it failed (the next run tries again): ...`) only in `dolly check`, `dolly unlock`, and `sync`/`adopt --debug`. Dolly never changes a `ca_file` with another name, because you wrote it.

For an AD `ldap:///` URL, Dolly binds with the account of that side, so it connects only to the URLs in the config (never to a host named in a certificate), through the same verified TLS as a run (`ldaps://` or StartTLS, with the `ca_file` or pins of that side). It never sends the password over a target without TLS.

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
