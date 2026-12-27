# Solar Monitor

One screen for two separate solar setups: an **APsystems EZ1** plug-in microinverter (with an optional **APmeter**) and an **EcoFlow Delta 3 Classic** power station.

![Solar Monitor showing solar power now, battery, grid power and daily charts](screenshot.png)

*Example numbers, not a real home.*

It runs quietly on a Windows PC and serves a small web page that any device on your home network can open.

- Solar watts now, and kWh today, for each source
- Delta 3 battery level, and power in and out
- Grid power in or out from the APmeter, with a warning if power is being exported
- Charts for today and the last 14 days, plus a CSV of every day
- An always-on-top corner panel for another Windows PC
- An iPhone widget

## What's in here

| Folder | What it is |
|---|---|
| `server/` | The main program, `SolarMonitor.exe` (Go) |
| `corner-panel/` | The small always-on-top panel, `SolarCorner.exe` (Go) |
| `iphone-widget/` | A script for the Scriptable app |
| `third-party-licenses/` | License texts for the projects in [CREDITS.md](CREDITS.md) |

## Build

Needs [Go](https://go.dev/dl/) 1.24 or newer and nothing else. On Linux, macOS or Git Bash:

    sh build.sh

Both programs end up in the `dist` folder.

Or build by hand on Windows:

    cd server
    go build -trimpath -ldflags "-s -w -H windowsgui" -o SolarMonitor.exe .
    cd ../corner-panel
    go build -trimpath -ldflags "-s -w -H windowsgui" -o SolarCorner.exe .

Run the tests with `go test .` inside `server/`.

## Set up

1. Run `SolarMonitor.exe` on a PC that stays on. If Windows Firewall asks, allow private networks.
2. In **Settings**, choose how to read the EZ1:
   - **Through my APsystems account.** The EZ1 stays in its normal mode, so the APmeter's zero export keeps working. This is also the only way to get grid readings.
   - **Directly over Wi-Fi.** Needs Local Mode turned on in the AP EasyPower app. Local Mode stops the EZ1 reporting to the cloud, which stops zero export.
3. Enter your EcoFlow app email, password and the Delta 3's serial number.
4. Open the address shown at the bottom of Settings on your phone or another PC.

**Corner panel:** start it once with the server's address, and it remembers it:

    SolarCorner.exe http://192.168.1.10:8377

Drag it anywhere. Right-click for size, corners and Start with Windows. Double-click for the full page.

**iPhone widget:** paste `solar-widget.js` into a new script in [Scriptable](https://scriptable.app), and change `YOUR-SERVER-IP` to your server's address. Then add a small Scriptable widget and pick that script.

## Good to know

- **Unofficial.** The account connections work the way the makers' phone apps do. They aren't supported by APsystems or EcoFlow and can break whenever those apps change.
- **Read only.** It never changes a setting on your equipment.
- **Keep it on your home network.** The page has no password, so don't open its port to the internet. Settings can only be changed on the PC it runs on.
- **Passwords** are encrypted by Windows for your user account and sent only to the service they belong to. They're stored in `%APPDATA%\SolarMonitor\settings.json`. Don't share that file.
- **The APmeter reads one clamp.** In a US home with two 120V legs, the grid figure covers one leg, not the whole house.
- The Delta 3's daily total only counts while the program is running.

## Tested with

One EZ1 (US model), one APmeter (shown as SEM1 in the app) and one Delta 3 Classic. Other models may need changes.

## Problems or ideas

Open an [issue](../../issues) and say which equipment you have and what happened. Leave out your passwords, serial numbers and addresses.

## License

[MIT](LICENSE) for this project. The projects it learned from have their own licenses, in `third-party-licenses/`. It comes with no warranty.

## Credits

See [CREDITS.md](CREDITS.md). The code was written by Claude, Anthropic's AI model, for the owner of this repository.
