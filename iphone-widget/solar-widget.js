// Solar Monitor widget for Scriptable
const URL_ = "http://YOUR-SERVER-IP:8377"
const fm = FileManager.local()
const file = fm.joinPath(fm.documentsDirectory(), "solar-last.json")
let d = null, live = true
try {
  const r = new Request(URL_ + "/api/status")
  r.timeoutInterval = 8
  const s = await r.loadJSON()
  if (s.app !== "solar-monitor") throw new Error("not Solar Monitor")
  d = { at: Date.now(), ez1: s.ez1.ok ? s.ez1.watts : null, eco: s.eco.ok ? s.eco.watts : null,
        kwh: (s.ez1_wh + s.eco_wh) / 1000, soc: s.soc,
        grid: s.grid && s.grid.ok ? s.grid.watts : null, warn: !!s.exporting }
  fm.writeString(file, JSON.stringify(d))
} catch (e) {
  live = false
  if (fm.fileExists(file)) d = JSON.parse(fm.readString(file))
}
const ink = Color.dynamic(new Color("#191919"), new Color("#efefef"))
const dim = Color.dynamic(new Color("#666666"), new Color("#9c9c9c"))
const w = new ListWidget()
w.setPadding(12, 14, 12, 14)
w.backgroundColor = Color.dynamic(new Color("#ffffff"), new Color("#191919"))
w.url = URL_
w.refreshAfterDate = new Date(Date.now() + 10 * 60 * 1000)
const text = (box, s, font, color) => {
  const t = box.addText(s)
  t.font = font; t.textColor = color; t.lineLimit = 1; t.minimumScaleFactor = 0.6
  return t
}
const watts = v => v == null ? "–" : Math.round(v) + " W"
const row = (name, value, hex, color) => {
  const h = w.addStack()
  h.centerAlignContent()
  text(h, "● ", Font.systemFont(10), new Color(hex))
  text(h, name, Font.systemFont(13), dim)
  h.addSpacer()
  text(h, value, Font.semiboldSystemFont(13), color || ink)
}
if (!d) {
  text(w, "Solar", Font.semiboldSystemFont(15), ink)
  w.addSpacer(6)
  const t = w.addText("Can't reach the server. Connect to home Wi-Fi.")
  t.font = Font.systemFont(13); t.textColor = dim
} else {
  const none = d.ez1 == null && d.eco == null
  const f = new DateFormatter()
  f.dateFormat = live ? "h:mm a" : "MMM d, h:mm a"
  text(w, (live ? "Solar at " : "Last: ") + f.string(new Date(d.at)), Font.systemFont(12), dim)
  text(w, none ? "–" : watts((d.ez1 || 0) + (d.eco || 0)), Font.boldSystemFont(28), ink)
  text(w, d.kwh.toFixed(2) + (live ? " kWh today" : " kWh that day"), Font.systemFont(12), dim)
  w.addSpacer()
  row("EZ1", watts(d.ez1), "#338ced")
  w.addSpacer(3)
  row("Delta 3", watts(d.eco) + (d.soc == null ? "" : " · " + Math.round(d.soc) + "%"), "#e76624")
  w.addSpacer(3)
  const g = d.grid == null ? "–" : Math.abs(Math.round(d.grid)) + (d.grid < 0 ? " W out" : " W in")
  row("Grid", g, "#00a888", d.warn && live ? new Color("#dc3c3d") : null)
}
Script.setWidget(w)
if (!config.runsInWidget) await w.presentSmall()
Script.complete()
