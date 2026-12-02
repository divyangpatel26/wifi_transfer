# WiFi Transfer

A Windows and Mac app for moving files between your computer and any phone (Android or iPhone) on the same Wi-Fi,
plus an LG TV app that saves files to a pen drive.
Nothing is installed on the phone: it scans a QR code and uses its web browser.

## Install on Windows

Run **`dist/WiFiTransfer-Setup-1.2.0.exe`** on the PC.

- Because the installer isn't code-signed, Windows SmartScreen may say "Windows protected your PC".
  Click **More info → Run anyway**.
- The installer adds a Start-menu entry, an optional desktop icon, an optional "Start with Windows",
  and a firewall rule so phones on your home network can connect without a pop-up.
- Uninstall from **Settings → Apps**. Your received files are kept.

Needs Windows 10 or 11 (64-bit). The app window uses Microsoft Edge WebView2, which is built in.
If it's missing, the app opens in your web browser instead.

## Install on a Mac

Open **`dist/WiFiTransfer-1.2.0.dmg`** and drag **WiFi Transfer** onto **Applications**.
Runs on macOS 13 (Ventura) or later, on both Apple Silicon and Intel Macs.

- The app isn't notarized by Apple. On the Mac that built it, it opens normally. On another Mac,
  the first launch is blocked: go to **System Settings → Privacy & Security** and click **Open Anyway**.
- If macOS asks whether WiFi Transfer may accept incoming network connections, choose **Allow**
  (phones and TVs connect to it), and allow access to the Downloads folder (where files are saved).
- Quit with **⌘Q** or by closing the window. Received files stay in `Downloads/WiFi Transfer`.

## Use

1. Open **WiFi Transfer** from the Start menu.
2. Scan the QR code with your phone's camera and tap the link.
3. **Phone → PC:** tap *Choose files to send*. Files go to `Downloads\WiFi Transfer`
   (change it with **Change…** at the bottom of the window).
4. **PC → phone:** drag files anywhere onto the window, then tap the download button on the phone.

The status at the top right shows when a phone is connected. The taskbar icon flashes when a file arrives.
Closing the window stops sharing.

## Send files to another Mac or PC

Two computers running WiFi Transfer on the same network (Mac and Windows in any combination) can pair and
send files straight to each other.

1. Open WiFi Transfer on both. Each lists the other under **Computers** (use **Refresh** to search again).
2. On one, click **Send Pair Request**. Both screens show the same 6-digit code.
3. On the other computer, check the code and click **Accept** (or **Decline**). Back on the first, confirm the
   code matches and click **Pair**. Both now show the device as **Paired**.
4. Click **Connect**. Once both show **Connected**, pick the computer under **Send to** above the drop area and
   send files as usual. They arrive in the other computer's WiFi Transfer folder.

Paired computers are remembered, even if their IP address changes: next time just click **Connect**.
Remove a pairing with the trash icon; that computer then needs a new, accepted request to connect again.
Pairing never sends files on its own.

If no computers appear: both must be on the same Wi-Fi (not a guest network), on Windows the network must
be **Private**, and on a Mac allow WiFi Transfer to find devices on the local network
(System Settings → Privacy & Security → Local Network) and to accept incoming connections.

## LG TV: save PC files to a pen drive

webOS apps can't write to USB drives, but the TV's own **Web Browser** can download to one.
The TV app (`dist/com.wifitransfer.tv_1.0.0_all.ipk`) uses that:

1. Open WiFi Transfer on the PC. On the TV, open **WiFi Transfer**. It searches the network and lists your PC.
2. Pick the PC and enter the PIN shown on the PC (once; the TV stays paired).
3. Plug your pen drive into the TV, select files with **OK**, and choose **Save to USB**.
4. The TV browser opens a page listing those files. Choose **Save** next to each one (or "Save all as one ZIP");
   the browser saves it to the pen drive. Press **Back** to return.

To get files from a phone onto the pen drive: send them from the phone to the PC first, then save them on the TV.
Unpair a TV from the PC window (trash icon under *Paired TVs*).

### Installing the TV app

LG only allows apps from its Content Store, or apps installed in **Developer Mode**:

1. Create a free account at [webostv.developer.lge.com](https://webostv.developer.lge.com).
2. On the TV, install **Developer Mode** from the LG Content Store, sign in, turn on **Dev Mode Status**
   and **Key Server**. The TV restarts. Open Developer Mode again and note the TV's IP and passphrase.
3. On a computer on the same network (needs Node.js):

```
./tv/install-on-tv.sh 192.168.1.50
```

Enter the passphrase when asked. Developer Mode lasts a limited time (the app shows the remaining time and
has an **Extend** button); if it lapses, the TV removes developer apps and you'd install again.
For a permanent install, the app would need to be published through LG Seller Lounge.

## Build the Mac app

On a Mac with Xcode command line tools and Go:

```
./build-mac.sh
```

Outputs `dist/mac/WiFi Transfer.app` and `dist/WiFiTransfer-1.2.0.dmg`. To sign and notarize for distribution
(needs a paid Apple Developer ID), set `SIGN_ID` to your "Developer ID Application" identity and
`NOTARY_PROFILE` to a `notarytool` keychain profile before running it.

## Build the Windows app (from macOS or Linux)

Needs Go 1.22+, `go-winres` (`go install github.com/tc-hib/go-winres@latest`), and NSIS (`brew install makensis`).

```
./build.sh
```

Outputs `dist/WiFiTransfer.exe` (portable app), `dist/WiFiTransfer-Setup-1.2.0.exe` (installer)
and `dist/com.wifitransfer.tv_1.0.0_all.ipk` (LG TV app; needs Node.js).

| Path | What it is |
| --- | --- |
| `main.go` | Web server, file transfer, PIN, settings |
| `platform_windows.go` | Native window (WebView2), folder picker, taskbar flash, Explorer integration |
| `platform_darwin.go`, `ui_darwin.m` | Native Mac window (WKWebView), menu bar, file/folder pickers, Dock bounce |
| `web/index.html` | The interface shown on both the PC and the phone |
| `installer/installer.nsi` | Installer script |
| `winres/winres.json` | Exe icon, version info, high-DPI manifest |
| `tools/mkicon` | Generates the app icon |
| `tv.go` | PC side of the TV app: discovery, pairing, the "Save to USB" page |
| `discovery.go` | Finds other computers with mDNS/DNS-SD (`_wifitransfer._tcp`) |
| `peers.go` | Computer pairing, sessions and sending files over mutual TLS |
| `identity.go`, `keystore_*.go` | Device key: macOS Keychain, Windows DPAPI |
| `peers_test.go` | Pairing tests (`go test ./...`) |
| `tv/app/` | The webOS TV app (plain ES5 for older TVs) |

## Security

Each start makes a new random 6-digit PIN (the QR code includes it). Only the PC itself can see the
PIN, change settings or open files. Traffic is plain HTTP on your local network: fine at home,
but avoid using it on public Wi-Fi.

Computer pairing is separate and encrypted. Each install has its own key (in the macOS Keychain, or protected
with Windows DPAPI); its fingerprint is the device ID. Computers talk over mutual TLS on the next port
(8766 by default) and trust each other only by that fingerprint, after a user on each side has checked the
same 6-digit code. The code is derived from both keys and fresh random values exchanged with a commitment,
so a device in the middle can't make the codes match. Requests expire after 2 minutes and can't be replayed.
Files sent between paired computers are encrypted in transit.

To try pairing with two copies on one computer, give each its own ports and profile folder:
`WiFiTransfer -port 9765 -profile /tmp/a` and `WiFiTransfer -port 9865 -profile /tmp/b`.
