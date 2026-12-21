# Changelog

What changes from one OffLok release to the next. Each release's notes on GitHub start with its section here.

## 0.6.8

- **Windows: on a poor Wi-Fi, the DNS no longer goes back and forth every minute.** When recursion struggled, OffLok
  moved to the network's DNS, but the restart of Unbound this needs was put off, and the check of the new mode asked
  the old Unbound, which failed: OffLok gave the DNS back to Windows, and took it again a minute later. A new mode
  now takes effect at once. After a failure, OffLok waits 1, then 2, 5 and 10 minutes before taking the DNS again
  (at once on a new network), and a check failing in the 30 seconds after a network change is tried again.
- **Unbound keeps its cache** when its configuration changes (a new network, the fallback and back), through its
  remote control, on 127.0.0.1 with certificates only root (SYSTEM) and Unbound may read. On Windows, Unbound is
  no longer restarted at each change. Leaving the fallback to the network's DNS still empties the cache.
- **Windows: OffLok starts again after a failed start**, not only after a crash; an offlokd that gives up gives
  the DNS back; damaged settings are set aside (`settings.json.bad`) instead of stopping OffLok at every boot;
  another program holding the local channel's name no longer stops OffLok.
- **Windows: local names (.lan, .home, the reverse of 192.168...) never go to a public resolver** set by hand
  before OffLok, only to the network's own DNS; link-local servers without their interface are left out.
- **Windows: a DNS you set on a connection while OffLok runs is kept** as that connection's own, and given back when
  OffLok is off (it was set back to OffLok and forgotten).
- **Windows: lighter at rest.** The network is read in one call instead of about twenty, every connection's DNS
  every 30 seconds, and the self-test runs after a change and every 30 seconds instead of every 5; the front reuses
  its sockets to Unbound and gives up on it after 4 seconds instead of 10.
- **Windows:** the command and the tray app no longer wait for ever on an OffLok that does not answer, and talk only
  to a channel of SYSTEM's or the administrators'; at the end of the install, the tray app starts without
  administrator rights; messages no longer speak of sudo or polkit (nor of polkit on macOS).
- **Blocking lists** are downloaded once names resolve (at boot, offlokd starts before the network), and tried again
  after 2, 5 and 15 minutes when that failed, not an hour later; a failure takes one line of the log.
- The window shows the network's DNS servers again.

## 0.6.7

- **All platforms:** Go 1.27.5, with the fixes for GO-2026-7037, GO-2026-7038, GO-2026-7049, GO-2026-7051 and
  GO-2026-7052 (net/http, its HTTP/2 and encoding/json), which OffLok's code reaches; golang.org/x/net 0.64.0,
  github.com/miekg/dns 1.1.74, golang.org/x/sys 0.51.0.
- **Android:** the build uses Gradle 9.9.3.

## 0.6.6

- **Windows, macOS and Android:** Unbound 1.26.3 from NLnet Labs ([their
  notes](https://github.com/NLnetLabs/unbound/releases/tag/release-1.26.3)).
- **macOS and Android:** OpenSSL 3.5.10, linked into Unbound, with the fixes for CVE-2026-107493, CVE-2026-107494,
  CVE-2026-107496, CVE-2026-120666, CVE-2026-121482, CVE-2026-124709, CVE-2026-35190, CVE-2026-84785, CVE-2026-84786,
  CVE-2026-88822, CVE-2026-88823, CVE-2026-95691, CVE-2026-95692 ([its
  notes](https://github.com/openssl/openssl/releases/tag/openssl-3.5.10)).

## 0.6.5

- **Windows: turning OffLok off or uninstalling it could leave a connection without DNS.** When a connection
  already pointed at OffLok as OffLok first saw it (a restore that did not take while the Wi-Fi reset, a crash),
  OffLok saved its own address as that connection's original DNS, and gave it back. It now never saves nor gives
  back a loopback address: the connection goes back to automatic (DHCP), and the files 0.6.4 or earlier saved that
  way are repaired.
- **Windows: Unbound keeps its cache through a Wi-Fi reconnection.** Windows cannot reload Unbound, so each
  change of the network's DNS restarted it, five or six times as a computer starts. It now restarts once the
  network has been stable for 10 seconds, and answers from its cache meanwhile.
- **Windows:** the router's link-local IPv6 addresses (`fe80::`), which Unbound cannot use without their interface,
  are no longer handed to it for local names.
- **Windows:** Unbound runs as LocalService again 10 minutes after Windows refused it once (asleep, shutting
  down), instead of as SYSTEM until offlokd restarts; offlokd stops as Windows begins to shut down.
- **Windows: the tray app, started at sign-in, runs no web view until its window is first opened** (some 200 MB
  and seven processes less).
- **Windows:** after an update, the downloaded installer and the programs set aside as `.old` are deleted.
- **macOS:** an update always goes to `/Applications/OffLok.app`. Before, the installer could put it in another
  copy of the app found on the Mac (one left in Downloads, for instance), and the old version stayed in use.
- **The log:** Unbound's connection failures while the network is gone are folded into one line a minute, with
  their count, and offlokd keeps two old logs instead of one.

## 0.6.4

- **Android: before OffLok's first start, the window says what its VPN does.** It stays on the phone and receives
  only your apps' DNS queries; OffLok asks the servers in charge of each name, records none of them and sends
  nothing to us. "I accept" goes on to Android's own question, "Not now" leaves OffLok off. Google Play asks every
  app with a VPN for this; every version shows it, once.

## 0.6.3

- **Windows: Unbound runs as LocalService, no longer as SYSTEM.** It reads what any server on the internet sends: a
  flaw in it now gives no one control of the computer, as on Linux and macOS, where it runs under an account of its
  own. Should Windows refuse, it runs as before, and OffLok's log says so.
- **offlok.org:** a privacy policy, in French and English: OffLok collects no personal data; what it keeps on your
  device, what it contacts, and what the VPN is for on Android.
- **Android:** with "Always-on VPN" and "Block connections without VPN" on, Android cuts every connection that does
  not go through OffLok, whose VPN carries DNS only: no page loads. The window now says so, with a button to
  Android's VPN settings, where that second setting can go off (Always-on VPN can stay on). Android 10 or later.
- **The window and the tray icon** use Wails 3.1.0.

## 0.6.1

- **A network can no longer turn DNSSEC off for names of its choice.** The domains a network declares (its search
  domains, a connection's DNS suffix) went to its DNS unchecked: one declaring `com` answered every .com name
  itself. OffLok now asks the public DNS first: a TLD or a signed domain stays OffLok's, DNSSEC-checked; a local one
  (`fritz.box`, a company's) still goes to the network.
- **Blocking: the exceptions lists write as `@@||name^|` or `@@|name^|` are read, and `$badfilter`.** They were
  skipped, so that sites a list lets through on purpose (unsubscribe links, banks) stayed blocked. An exception
  never unblocks a malicious site but a list of malicious sites' own. Lists come over HTTPS only (or HTTP from your
  own computer).
- **macOS:** the menu bar app has the administrator's prompt run only a command no one but root can change (the
  command moves to `/usr/local/libexec/offlok`, `/usr/local/bin/offlok` links to it); OffLok reads the network
  settings every 30 seconds instead of 5, which saves the battery.
- **Windows:** the local channel lets a program that connects and sends nothing go after 30 seconds, and the tray
  app and the command make sure they talk to OffLok's service.
- **Releases** build OpenSSL, Unbound and libunbound from their checked sources, never from a cache; Go 1.27.4
  (GO-2026-6859), golang.org/x/net 0.62.0. Every day, Go's vulnerability database is asked about OffLok's code.
- `offlokd.log` stays under 1 MB while OffLok runs, not only at its start.

## 0.6.0

- **macOS**, 13 or later, Apple silicon and Intel: `offlok-0.6.0.pkg` installs offlokd under launchd, Unbound
  1.26.2 built with OpenSSL 3.5.9, OffLok in the menu bar with its window, and the `offlok` command. Every network
  service points at OffLok; `sudo /usr/local/libexec/offlok/uninstall.sh` gives each its original DNS back. The
  package is not signed yet: macOS asks to allow it once, in System Settings › Privacy & Security.
- **Android**, 9 or later: `offlok-0.6.0.apk` makes the phone its own DNS, through a VPN that carries DNS queries
  only. Unbound 1.26.2 and OpenSSL 3.5.9 run inside the app; DNSSEC is checked on the phone; the fallback, strict
  mode and blocking work as on computers, in the computers' window, with a Quick Settings tile. The app says when
  Android's Private DNS setting or another VPN app gets around it. F-Droid and Google Play come next.
- **Updates on macOS**, as on Windows: OffLok installs a new release's package itself, once its signature checks.
- **Unbound's and OpenSSL's security fixes reach the Mac and Android** as Unbound's reach Windows: a daily watch
  checks their signatures and proposes a new OffLok release.
- **offlok.org:** the Mac's and Android's downloads, how to open the Mac's package, a "Donate" button (Liberapay),
  and a picture when a link to it is shared.

## 0.5.1

- **Windows: the window opens out of the tray icon**, as Windows's own flyouts do: no frame and no taskbar button,
  next to the icon, closed by a click elsewhere or by Escape. UAC's prompt for one of its settings leaves it open.
- **The app has its icon**: the window and the taskbar showed none on Windows.
- **The mark is full inside its ring**, a very dark teal behind the gold tree: in the app, the tray, the installer,
  the packages and the website.

## 0.5.0

The first release.

- **Your computer as its own DNS resolver.** Unbound, recursive from the root servers, listening on the loopback
  only: QNAME minimisation, DNSSEC with the root's trust anchors, serve-stale, no query log. Local names and
  private reverse zones still go to the network's DNS.
- **Never breaks your internet on purpose.** Every change is self-tested; a failure gives the system its original
  DNS back and OffLok tries again a minute later. Turning OffLok off or uninstalling it gives every connection its
  original DNS back.
- **When the root servers are out of reach** (a hotel's Wi-Fi, a network that blocks port 53): your
  DNS-over-TLS resolver if you set one, otherwise the network's DNS, shown in orange. Strict mode never falls back;
  "Sign in to this network" lets the network's DNS through for 5 minutes, for a captive portal.
- **Blocking, off at first:** ads, trackers, malicious sites and your own lists, one switch each; "Is this site
  blocked?", "Trust this site", a 10-minute pause.
- **A tray icon and a window**, in English and French, and the `offlok` command. Settings are for administrators
  unless an administrator opens them to everyone.
- **Linux:** `.deb` and `.rpm` packages for amd64 and arm64, with systemd-resolved or `/etc/resolv.conf`; the
  desktop app for amd64 (GTK 3, WebKitGTK 4.1).
- **Windows 10 (version 2004) and 11, 64-bit:** an installer with NLnet Labs' Unbound 1.26.2, a service, the DNS
  of every network interface, IPv4 and IPv6. Unbound takes a spare port when Windows reserved its usual one
  (Hyper-V, WSL, Docker).
- **Updates:** once a day OffLok looks for a new release on GitHub (it can be turned off). An update is installed
  only once its signature by OffLok's release key and every file's SHA-256 check out.
