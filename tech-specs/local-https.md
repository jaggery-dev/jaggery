# Jaggery: HTTPS for the house's names (track T)

**Status: agreed 2026-12-10. T1 and T2 built 2026-12-13; T3 built 2026-12-13; T4, a week on real devices, is next.** Discussion belongs in the track's issue. [docs/security.md](../docs/security.md) and [docs/how-it-works.md](../docs/how-it-works.md) say what works today.

**Goal:** a phone that has trusted the house once opens `https://jaggery.local`, `https://ai.local` and `https://chat.local` with no warning, and keeps doing so when the name holder changes.

**Done when:** on a house of `nas` and `desktop`, Alex installs the house certificate on a phone from `http://jaggery.local/trust`; `https://chat.local` opens with a padlock and a passkey can be registered there; `nas` is switched off, `desktop` takes the names, and the same address still opens without a warning; `http://` keeps working throughout, on that phone and on one that never trusted the house.

## Why this belongs in Jaggery

Three problems already written down come from plain HTTP on the house's names:

- **Safari tries HTTPS first** for a bare `.local` name it hasn't visited ([decisions.md](decisions.md)), so typing `jaggery.local` fails until someone adds `http://`.
- **Apps behind app names can't use secure-page features.** Passkeys, the clipboard, the camera and service workers need a secure page. App names made `chat.local` possible ([app-names.md](app-names.md)) but left it `http://`.
- **Anyone who can watch the Wi-Fi reads the traffic** between a phone and `ai.local`: prompts, answers, files written through `/mcp` ([security-local.md](security-local.md)).

Public certificate authorities don't issue certificates for `.local`, so the house has to be its own. Pairing doesn't use a certificate authority (each machine signs its own certificate and peers pin its key), so this is new. Jaggery already answers for these names and already forwards app traffic on the name holder; adding TLS there needs only Go's standard library (`crypto/x509`, `crypto/tls`). The alternative, a separate proxy such as Caddy with its own local CA, is something the owner would have to set up and keep in step with the name holder by hand.

## How it works

```
phone ── https://chat.local ──▶ name holder :443 ── TLS: leaf ◀ house key ◀ house root ── languard ──▶ desktop:3000
          trusts the house root once                 the holder signs its own leaves
```

- **A root that signs once, and a house key that signs the rest.** The house root is an ECDSA P-256 certificate valid for ten years (browsers don't accept Ed25519 for websites, so machine identity keys can't be used). It signs one intermediate certificate, the **house key**, and then its private key is deleted: it is never written to disk. Both carry **name constraints**, marked critical: `.local` names only (decision 4), and no IP addresses. Every certificate a machine signs is signed with the house key.
- **Why two certificates.** Browsers must check name constraints on an intermediate (RFC 5280), and checking them on a root a person installed is optional. Checked on 2026-12-10 with a certificate for `example.com`: signed directly by a constrained root, Go, OpenSSL and NSS (Firefox) refused it; with the constraint only on the root, Go and OpenSSL accepted it. With the constraint on the intermediate, all three refused it. So the key that travels can't make a certificate for a real website that any browser accepts, even if it leaks.
- **Made automatically, by the name holder.** A machine that has held the names for 2 minutes and finds no house key in the house (neither its own nor one any reachable approved peer reports) makes one. Nobody has to ask: the work a person does is trusting the root on each device (decision 7).
- **One house key, even if two were made.** Two machines can each make one: two houses that merge, or a holder change during a split. Every machine reports the root it has (fingerprint, generation, when made) in its inventory, and all of them pick the same one: the highest generation, then the oldest, then the lowest fingerprint. A machine holding another root throws it away and takes the chosen one. Devices that trusted the losing root have to trust the house again, and `jag https status` says so.
- **Only always-on machines receive the key.** A machine that isn't a laptop fetches the house key from an approved peer that has it, over the existing mutual-TLS connection (`internal/secure`). A laptop never receives it; it has one only if it made one itself, in a house of laptops (decision 5). The key is stored `0600` in the state directory, in a new state file that `internal/compat` versions, so a rolled-back build can still start. A machine that hasn't been approved never sees it. The root certificate (not a key) goes to every machine, so any machine can offer it for trust.
- **The name holder issues its own certificates.** Whichever machine holds the names signs a certificate for each name it answers for (`jaggery.local`, `ai.local`, every app name), valid for 90 days and renewed when 30 are left. Certificates never leave the machine that made them. When the holder changes, the new holder already has the key and issues its own; a phone that trusts the root accepts either. A holder without the key (a laptop standing in) doesn't listen on 443, and `http://` carries on.
- **Port 443 alongside port 80.** Every machine holding the house key listens on 443 as well (so a phone whose cache still points at the last holder gets a good certificate), picking the certificate by the name asked for (SNI). The same `languard` checks apply, and app names are forwarded exactly as on port 80, with `X-Forwarded-Proto: https`. On Linux, 443 needs the same `CAP_NET_BIND_SERVICE` the unit already has for 80. Port 7373 stays plain HTTP.
- **Nothing is forced.** No redirect from `http://` to `https://`, and no HSTS (decision 2). A device that hasn't trusted the house keeps working, and so do programs using `http://ai.local` (`curl`, the OpenAI SDKs), which wouldn't know the house root.
- **Trusting the house on a device.** `http://jaggery.local/trust` offers the root as a `.crt` and, for iPhone, iPad and Mac, a `.mobileconfig` profile, with its fingerprint in large type and steps for each platform. `jag https trust`, on a house machine, adds it to that machine's own trust store after the person confirms, and prints the same fingerprint so it can be compared with the one on the phone. Per platform:
  - **iPhone and iPad:** install the profile, then switch on full trust under Settings → General → About → Certificate Trust Settings. Both steps are needed.
  - **Android:** Settings → Security → Install a certificate → CA certificate. Chrome trusts it; most other apps don't (Android 7 and later ignore user-added certificates unless an app opts in).
  - **macOS:** open the profile, or `jag https trust`. Safari and Chrome use the system keychain.
  - **Linux:** `jag https trust` adds it to the system store. Firefox keeps its own list on every platform and needs it imported there too.
- **`jag https status`** shows the root's fingerprint, which machines hold the key, and the certificates this machine has issued. `jag doctor` warns when 443 can't be opened on the holder.
- **Replacing the house root.** `jag https rotate`, at a terminal, makes a new root and house key with the next generation, which the whole house then picks; every device has to trust the new root (decision 6).

## Decisions

1. **One house root, name-constrained, whose key signs one name-constrained house key and is then deleted; the house key is shared over mutual TLS with machines that can hold the names.** Agreed 2026-12-04; the intermediate added 2026-12-10, after the check above. Alternatives considered: one CA per machine (no key copying, but a phone has to trust every machine's root, and again whenever a machine joins); only the first holder signs (simplest, but HTTPS stops whenever that machine is away).
2. **443 next to 80, no redirect, no HSTS.** Agreed 2026-12-10. Forcing HTTPS would break every device and program that hasn't trusted the house, and HSTS can't be undone from the house's side.
3. **Certificates never leave the machine that issued them.** Agreed 2026-12-10. Only the house key travels, and only to eligible machines; certificates are cheap to make.
4. **`.local` only.** Agreed 2026-12-10: the suffix the house answers for over mDNS. `.lan`, `.home.arpa` and `.internal` pass `languard` but nothing in Jaggery answers for them; they can be added when tier-2 DNS (A6) is built, with a new root.
5. **A laptop holds the key only if it made it.** Agreed 2026-12-10. Laptops travel and are the machines most often lost, so the key is never sent to one. A house of laptops still gets HTTPS: the laptop holding the names makes the key. In a house with an always-on machine, HTTPS stops while a laptop stands in as holder, and `http://` carries on.
6. **After `jag forget` of a machine that held the key, recommend `jag https rotate`.** Agreed 2026-12-10: say so in `jag forget`'s output and in `jag doctor`, but don't rotate automatically, because every device would have to trust the house again. No revocation lists: browsers don't check them for a root a person installed.
7. **The house key is made automatically.** Agreed 2026-12-10, over making it only when a person runs a command: the root is no use until a person trusts it on a device, which is the step that needs them. Rotation stays at a terminal.

## What this changes in the security review

New cases, now in [security-local.md](security-local.md):

| It can | Limited by |
|---|---|
| A rogue program running as the agent's user on a machine holding the key can impersonate any `.local` name to every device that trusts the house | Name constraints on the house key: no public names, refused by Go, OpenSSL and NSS. Only always-on machines receive the key. `jag https rotate` after removing a machine |
| An approved machine can report a root with a higher generation, and the house picks it | Devices don't trust that root, so `https://` fails loudly; `jag https status` names the machine that made it. An approved machine can already do worse |
| A device on the network can still claim `ai.local` over mDNS | It can't present a certificate the phone trusts, so `https://` fails loudly instead of quietly sending prompts to it. `http://` is unchanged |

## Not in this track

- **Publicly trusted certificates.** Possible with a domain we'd run and DNS challenges (the way some media servers do it), but that's a service and an account with us: ROADMAP's "won't do".
- **HTTPS by default for programs using `ai.local`.** They keep `http://`; anyone who wants HTTPS can point a program at the root with its usual setting (`SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`).
- **Certificates for `machine.local:port`** addresses. They stay the plain-HTTP fallback.
- **Remote access** from outside the house.

## Slices

| # | Slice | Done when |
|---|---|---|
| T1 | **The house key.** Make the root and house key with name constraints; store them through `internal/compat`; report the root in the inventory; pick one house-wide; fetch the key over mutual TLS (not laptops). `jag https status`. **Built 2026-12-13**, with a test-house scenario. | Test house: every machine reports the same root; always-on machines hold the key, a laptop doesn't; a certificate for `example.com` signed with the key fails Go's verification against the root. |
| T2 | **443 on the name holder.** A certificate per name, picked by SNI; renewal; app-name forwarding on 443; `jag https root` to save the root by hand. **Built 2026-12-13**: every machine holding the key listens, not only the holder, so a stale cache still gets a good certificate; HTTP/1.1 only, so apps' WebSockets work; certificates are kept in memory. | Test house: `curl --cacert root.crt https://ai.local/v1/models` and `https://echo.local` (the fake app) work; after the holder changes, both still verify. |
| T3 | **Trusting the house.** `/trust` page, `.mobileconfig`, `jag https trust`, `jag https rotate`, the `jag doctor` check. **Built 2026-12-13**, with `jag https rotate` at a terminal (not on a laptop while an always-on machine is there), its reminder in `jag forget` and `jag doctor` (`https-rotate.json`), also an HTTPS section in Settings on the page, and 443 in the firewall dial-back. | The fingerprint on `/trust` matches `jag https status`; `jag https trust` works on Linux and macOS. |
| T4 | **Real devices for a week.** iPhone, Android with Chrome, Safari and Chrome on a Mac, Firefox; a passkey on a named app. | Per-platform notes in the docs are written from what happened; docs/security.md and how-it-works.md say what HTTPS covers. |

## Open questions

- **Passkeys on `.local`.** Chrome lets a page use its own host as the passkey's site name (`chat.local` for `chat.local`) once the page is secure; it refuses a parent like `local`, which is fine. Safari is unchecked: T4.
- **Android apps other than Chrome** with `https://chat.local`: T4.
