# Open the house over HTTPS

Every device that trusts the house opens `https://jaggery.local`, `https://ai.local` and the apps' names (such as `https://chat.local`) without a warning. On a secure page, apps can use passkeys, the camera and the clipboard, and nobody else on the Wi-Fi can read what you send. `http://` keeps working on every device, trusted or not.

## How it works

Jaggery gives the house its own certificate, made by the machine answering for `jaggery.local` a few minutes after it starts. It only works for names ending in `.local`, so it can't be used to pretend to be any other website. Machines that aren't laptops keep the key that signs it, and serve HTTPS on port 443. Check it with:

```sh
jag https status
```

The first line is the certificate's fingerprint. When you trust the house on a device, check that the device shows the same one.

## On a phone, tablet or another computer

Open `http://jaggery.local/trust` on the device (or Settings → HTTPS on the page) and follow the steps for it. In short:

- **iPhone and iPad:** in Safari, tap **iPhone, iPad or Mac**, install the profile from Settings, then switch on **Jaggery house root** under Settings → General → About → Certificate Trust Settings.
- **Mac:** download the profile and install it from System Settings.
- **Android:** download `house.crt`, then in Settings search for **CA certificate** and install it. Chrome trusts it; most other apps don't.
- **Windows:** open `house.crt` and install it for the local machine in Trusted Root Certification Authorities.
- **Firefox** may keep its own list: import `house.crt` under Settings → Privacy & Security → Certificates.

## On a machine running Jaggery

```sh
jag https trust
```

It shows the fingerprint and the commands it runs (with `sudo`), and asks first. It knows macOS, Debian and Ubuntu (Raspberry Pi OS too), Fedora and Arch.

## In a program

Programs that use `ai.local` can keep `http://`. For HTTPS, give them the certificate:

```sh
jag https root > house.crt
curl --cacert house.crt https://ai.local/v1/models
```

Most tools take the same file through their usual setting, such as `SSL_CERT_FILE` or `REQUESTS_CA_BUNDLE`.

## Replace the house's certificate

Do this when a machine that held the house key was lost, stolen, or left the house for good; `jag forget` and `jag doctor` say when. On a machine that isn't a laptop:

```sh
jag https rotate
```

It asks first. The whole house moves to the new certificate within a minute (`jag https status` shows each machine). Then, on each device, trust the new one from `http://jaggery.local/trust` and remove the old one: on an iPhone or Mac under Settings → General → VPN & Device Management, on Android under Settings → Security → Trusted credentials → User. Until a device removes it, a machine that kept the old key could still sign for the house's names there.

## When it doesn't work

- **The device still warns.** Check it trusted the certificate whose fingerprint `jag https status` shows. On an iPhone, the second step (Certificate Trust Settings) is the one people miss.
- **`https://` doesn't answer at all.** Run `jag doctor`. Its `https` line says whether the machine answering for the names serves port 443, and how to fix it if not. A laptop standing in for an always-on machine doesn't hold the key, so HTTPS waits until the always-on machine is back.
- **The house picked another certificate** (two houses joined, for example). `jag https status` says so; trust the new one on each device.
