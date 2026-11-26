# WiFi Transfer

A Windows app for moving files between your PC and any phone (Android or iPhone) on the same Wi-Fi.
Nothing is installed on the phone: it scans a QR code and uses its web browser.

## Install

Run **`dist/WiFiTransfer-Setup-1.0.0.exe`** on the PC.

- Because the installer isn't code-signed, Windows SmartScreen may say "Windows protected your PC".
  Click **More info → Run anyway**.
- The installer adds a Start-menu entry, an optional desktop icon, an optional "Start with Windows",
  and a firewall rule so phones on your home network can connect without a pop-up.
- Uninstall from **Settings → Apps**. Your received files are kept.

Needs Windows 10 or 11 (64-bit). The app window uses Microsoft Edge WebView2, which is built in.
If it's missing, the app opens in your web browser instead.

## Use

1. Open **WiFi Transfer** from the Start menu.
2. Scan the QR code with your phone's camera and tap the link.
3. **Phone → PC:** tap *Choose files to send*. Files go to `Downloads\WiFi Transfer`
   (change it with **Change…** at the bottom of the window).
4. **PC → phone:** drag files anywhere onto the window, then tap the download button on the phone.

The status at the top right shows when a phone is connected. The taskbar icon flashes when a file arrives.
Closing the window stops sharing.

## Build (from macOS or Linux)

Needs Go 1.22+, `go-winres` (`go install github.com/tc-hib/go-winres@latest`), and NSIS (`brew install makensis`).

```
./build.sh
```

Outputs `dist/WiFiTransfer.exe` (portable app) and `dist/WiFiTransfer-Setup-1.0.0.exe` (installer).

| Path | What it is |
| --- | --- |
| `main.go` | Web server, file transfer, PIN, settings |
| `platform_windows.go` | Native window (WebView2), folder picker, taskbar flash, Explorer integration |
| `web/index.html` | The interface shown on both the PC and the phone |
| `installer/installer.nsi` | Installer script |
| `winres/winres.json` | Exe icon, version info, high-DPI manifest |
| `tools/mkicon` | Generates the app icon |

## Security

Each start makes a new random 6-digit PIN (the QR code includes it). Only the PC itself can see the
PIN, change settings or open files. Traffic is plain HTTP on your local network: fine at home,
but avoid using it on public Wi-Fi.
