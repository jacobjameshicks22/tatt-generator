# PC Lights Remote

Control a PC's RGB lighting from a phone. A small program runs on the PC and
serves a control page to any phone on the same Wi-Fi. It drives the lights
through [OpenRGB](https://openrgb.org).

## Setup (Windows)

1. Install OpenRGB and run it as administrator. Close MSI Center / Mystic Light
   first, since the two fight over the lights.
2. In OpenRGB open the **SDK Server** tab and press **Start Server**.
3. Run `dist/PCLightsRemote.exe`. Allow it through Windows Firewall on
   private networks when asked.
4. On the phone, open the address the window prints (for example
   `http://192.168.1.20:8080`) in Chrome. Use Chrome's menu → **Add to Home
   screen** to get an app icon.

Options: `-port 8080` changes the port, `-openrgb host:port` points at a
different OpenRGB server.

Anyone on the same network can open the page, so use it on a home network only.

## Build

    go build -o dist/PCLightsRemote.exe .     # on Windows
    GOOS=windows GOARCH=amd64 go build -o dist/PCLightsRemote.exe .   # elsewhere
