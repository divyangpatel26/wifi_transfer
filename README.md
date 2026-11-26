# WiFi Transfer

A Windows and Mac app for moving files between your computer and any phone (Android or iPhone) on the same Wi-Fi,
plus an LG TV app that saves files to a pen drive.
Nothing is installed on the phone: it scans a QR code and uses its web browser.

## Install on Windows

Run **`dist/WiFiTransfer-Setup-1.1.0.exe`** on the PC.

- Because the installer isn't code-signed, Windows SmartScreen may say "Windows protected your PC".
  Click **More info → Run anyway**.
- The installer adds a Start-menu entry, an optional desktop icon, an optional "Start with Windows",
  and a firewall rule so phones on your home network can connect without a pop-up.
- Uninstall from **Settings → Apps**. Your received files are kept.

Needs Windows 10 or 11 (64-bit). The app window uses Microsoft Edge WebView2, which is built in.
If it's missing, the app opens in your web browser instead.

## Install on a Mac

Open **`dist/WiFiTransfer-1.1.0.dmg`** and drag **WiFi Transfer** onto **Applications**.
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

Outputs `dist/mac/WiFi Transfer.app` and `dist/WiFiTransfer-1.1.0.dmg`. To sign and notarize for distribution
(needs a paid Apple Developer ID), set `SIGN_ID` to your "Developer ID Application" identity and
`NOTARY_PROFILE` to a `notarytool` keychain profile before running it.

## Build the Windows app (from macOS or Linux)

Needs Go 1.22+, `go-winres` (`go install github.com/tc-hib/go-winres@latest`), and NSIS (`brew install makensis`).

```
./build.sh
```

Outputs `dist/WiFiTransfer.exe` (portable app), `dist/WiFiTransfer-Setup-1.1.0.exe` (installer)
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
| `tv/app/` | The webOS TV app (plain ES5 for older TVs) |

## Security

Each start makes a new random 6-digit PIN (the QR code includes it). Only the PC itself can see the
PIN, change settings or open files. Traffic is plain HTTP on your local network: fine at home,
but avoid using it on public Wi-Fi.
