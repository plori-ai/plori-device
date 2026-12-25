# Plori Device

Plori Device is the Go module for the part of Plori Desktop that runs on your computer. You need a Plori account to connect the device to Plori.

| Package | What it does |
| --- | --- |
| `core` | Pairs or signs in, connects to Plori, manages capability switches, and opens local MCP sessions. |
| `browser` | Runs Chrome in a separate Plori profile and controls it through the Chrome DevTools Protocol (CDP). |
| `cookieimport` | Copies sign-in cookies for selected sites from a Chrome profile into Plori's browser profile. |
| `devicewire` | Defines the messages and types used by the device connection. |
| `machinewire` | Defines the messages that connect your own computers to each other. |

Plori Desktop runs on macOS, Windows and Linux. The headless `plori desktop` command uses `core` and `browser` on macOS and Linux.

## Build and test

Use the Go version in `go.mod`. Install Python 3 for the cookie import tests. Run these commands from the module root.

```sh
go build ./...
go vet ./...
go test ./...
```

The browser tests that start Chrome run only when `PLORI_TEST_CHROME_BINARY` holds the path of a Chrome or Chromium executable. On Linux, run them under `xvfb-run -a`.

## Browser access

The macOS app asks for permission when you enable browser access. The agent can use pages and signed-in sites in Plori's browser profile. Page content can enter the agent's context in Plori.

## Network guard

The browser tool opens HTTP and HTTPS addresses. Plori's browser profile sends its web traffic through a local SOCKS5 proxy. The proxy checks each address before it connects. It blocks loopback, private, link-local, shared carrier-grade NAT, reserved, and unspecified addresses. It also checks addresses after redirects and in page scripts. Networks that require an upstream proxy cannot use this browser.

An agent that runs on your computer can open a page that it serves at `http://localhost:PORT`, `http://127.0.0.1:PORT` or `http://[::1]:PORT`. That page opens in a separate browser context without the cookies, storage or sign-ins of Plori's browser profile. The context has its own proxy, which permits public addresses and that one port. It blocks other local ports and private addresses. Requests that arrive through the Plori connection cannot open local pages.

`Options.AllowLocal` turns off the proxy and the address checks. Set it to attach to a Chrome browser that Plori did not start.

## File uploads

The agent can attach a file from your computer to a page only when the file is in an allowed folder. The `upload_directories` list in the settings file that `Options.UploadSettingsPath` names holds the allowed folders. Plori Desktop keeps this list in `desktop-upload-settings.json` in its settings folder. The list is empty by default.

## Sign-in import

To import sign-ins in the macOS app, review the Chrome profile and sites, then click **Import**. The importer needs read access to Chrome's cookie database. macOS can prompt for access to **Chrome Safe Storage** to decrypt cookies. The importer copies cookies to Plori's local browser profile and leaves the source cookies intact.

## Versioning

The module is at v0. Its API, including the `devicewire` message types and relay routes, can change in a minor release.

## Contributing

This repository is a copy of a directory in Plori's private repository. It updates after each Plori release. You can open issues and pull requests here. We apply accepted changes in the private repository, and the next update copies them here.

## License

[Apache License 2.0](LICENSE).
