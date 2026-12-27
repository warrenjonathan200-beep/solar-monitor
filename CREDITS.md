# Credits

This project was written from scratch, but it depends on what these people worked out and published. Their license texts are in `third-party-licenses/`.

## Used in this project

| Project | By | License | What was used | Where |
|---|---|---|---|---|
| [apsystems-easypower-ha](https://github.com/Meyblaubaer/apsystems-easypower-ha) | Sven Meyhöfer | MIT | How to sign in to an APsystems account and read an EZ1, including the app ID, app secret and public key from the AP EasyPower app | `server/apcloud.go` |
| [solar-dashboard](https://github.com/msterrek/solar-dashboard) | msterrek | MIT | How to find and read the APmeter through the same account | `server/apcloud.go` |
| [hassio-ecoflow-cloud](https://github.com/tolwi/hassio-ecoflow-cloud) | tolwi and contributors | Apache 2.0 | EcoFlow sign-in, message topics, message layout and Delta 3 field numbers. Its message definitions also made the test samples | `server/ecoflow.go`, `server/app_test.go` |
| [APsystems-EZ1-API](https://github.com/SonnenladenGmbH/APsystems-EZ1-API) | Sonnenladen GmbH | MIT | The EZ1's Local Mode addresses and readings | `server/ez1.go` |

## Looked at for reference

- [ha-ef-ble](https://github.com/gnox/ha-ef-ble) by gnox (Apache 2.0): used to cross-check which EcoFlow models and solar readings are supported. No code was taken from it.

## Tools

- [Go](https://go.dev) and its standard library (BSD 3-Clause). There are no other code libraries.
- [Scriptable](https://scriptable.app) by Simon B. Støvring runs the iPhone widget. It isn't included here.

The icon was made for this project.

## Trademarks

APsystems, EZ1, APmeter and AP EasyPower belong to APsystems. EcoFlow and Delta 3 belong to EcoFlow. This project isn't connected to or endorsed by either company.
