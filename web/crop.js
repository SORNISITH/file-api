// crop: a window to move, zoom and cut a picture; import { crop } from "/api/files/crop.js"
const words = {
  km: { "Move and zoom": "រំកិល និងពង្រីក", "Zoom": "ពង្រីក", "Use it": "ប្រើរូបនេះ", "Cancel": "បោះបង់", "Another picture": "រូបផ្សេង", "This file is not a picture.": "ឯកសារនេះមិនមែនជារូបភាពទេ។" },
  vi: { "Move and zoom": "Di chuyển và thu phóng", "Zoom": "Thu phóng", "Use it": "Dùng ảnh này", "Cancel": "Hủy", "Another picture": "Ảnh khác", "This file is not a picture.": "Tệp này không phải là ảnh." },
  zh: { "Move and zoom": "移动和缩放", "Zoom": "缩放", "Use it": "使用", "Cancel": "取消", "Another picture": "换一张", "This file is not a picture.": "此文件不是图片。" },
}
const t = (text) => words[document.documentElement.lang.slice(0, 2)]?.[text] || text
const page = `<style>
:host{color-scheme:inherit}*{box-sizing:border-box}
dialog{width:min(var(--wide),100vw - 1.5rem);max-width:none;max-height:calc(100dvh - 1rem);margin:auto;padding:1rem;overflow:auto;border:1px solid var(--line,#8888);border-radius:var(--nz-round,0);background:var(--panel,var(--card,var(--bg,Canvas)));color:var(--text,var(--ink,CanvasText));font:inherit}
dialog::backdrop{background:#000a}h2{margin:0 0 .8rem;font-size:1.15rem}
#box{position:relative;width:100%;max-width:calc(58dvh*var(--ratio));margin:auto;aspect-ratio:var(--ratio);overflow:hidden;background:#fff;border:1px solid var(--line,#8888);cursor:grab;touch-action:none;user-select:none}#box:active{cursor:grabbing}#box:focus-visible{outline:.2rem solid var(--primary,Highlight);outline-offset:.15rem}
img{position:absolute;left:50%;top:50%;max-width:none;pointer-events:none}
label{display:flex;align-items:center;gap:.8rem;margin:.8rem 0}input[type=range]{flex:1;min-width:0;height:2.75rem;accent-color:var(--primary,Highlight)}
p{display:flex;flex-wrap:wrap;gap:.6rem;margin:0}button{min-height:2.75rem;padding:.4rem 1rem;border:1px solid var(--line,#8888);border-radius:var(--nz-round,0);background:none;color:inherit;font:inherit;cursor:pointer}#use{background:var(--primary,Highlight);color:var(--on,var(--on-button,var(--nz-on-primary,HighlightText)));font-weight:700}#other{margin-left:auto}
button:focus-visible{outline:.2rem solid var(--primary,Highlight);outline-offset:.15rem}#bad:not(:empty){margin:.6rem 0;color:#c0392b}
</style><dialog aria-labelledby="name"><h2 id="name"></h2><div id="box" tabindex="0" role="group"><img alt="" draggable="false"></div><label><span id="zoom_name"></span><input id="zoom" type="range" min="1" max="5" step="0.01" value="1"></label><p id="bad" role="alert"></p><p><button type="button" id="use"></button><button type="button" id="no"></button><button type="button" id="other"></button><input type="file" id="file" accept="image/jpeg,image/png,image/webp" hidden></p></dialog>`

// crop: source = a File or an address of this site, ratio = width / height, whole = all of the picture can stay, with white around it; null = cancelled.
export async function crop(source, { ratio = 1, whole = false, most = 1600 } = {}) {
  const host = document.createElement("div"), root = host.attachShadow({ mode: "open" })
  root.innerHTML = page
  const $ = (id) => root.getElementById(id), box = root.querySelector("dialog"), img = root.querySelector("img"), stage = $("box"), zoom = $("zoom")
  box.style.setProperty("--ratio", ratio); box.style.setProperty("--wide", ratio > 1.5 ? "60rem" : "32rem")
  $("name").textContent = t("Move and zoom"); stage.ariaLabel = t("Move and zoom"); $("zoom_name").textContent = t("Zoom"); $("use").textContent = t("Use it"); $("no").textContent = t("Cancel"); $("other").textContent = t("Another picture")
  let name, old, x = 0, y = 0 // the middle of the picture, in parts of the box
  const size = () => { // width and height of the picture, in parts of the width of the box
    const w = img.naturalWidth, h = img.naturalHeight, first = (whole ? Math.min : Math.max)(1 / w, 1 / ratio / h) * zoom.value
    return [w * first, h * first]
  }
  const draw = () => {
    const [w, h] = size(), high = 1 / ratio, mx = Math.abs(w - 1) / 2, my = Math.abs(h - high) / 2
    x = Math.min(mx, Math.max(-mx, x)); y = Math.min(my, Math.max(-my, y))
    const wide = stage.clientWidth
    img.style.width = w * wide + "px"; img.style.height = h * wide + "px"
    img.style.transform = `translate(-50%,-50%) translate(${x * wide}px,${y * wide}px)`
  }
  // scale: zooms and keeps the point under the finger or the mouse.
  const scale = (to, px = 0, py = 0) => { const was = Number(zoom.value); zoom.value = to; const by = zoom.value / was; x = px + (x - px) * by; y = py + (y - py) * by; draw() }
  const load = async (from) => {
    $("bad").textContent = ""; $("use").disabled = true
    const next = typeof from === "string" ? from : URL.createObjectURL(from)
    try { img.src = next; await img.decode(); if (!img.naturalWidth) throw 0 } catch { $("bad").textContent = t("This file is not a picture."); if (next !== from) URL.revokeObjectURL(next); return }
    if (old) URL.revokeObjectURL(old)
    old = next === from ? "" : next; name = typeof from === "string" ? "picture" : from.name.replace(/\.[^.]*$/, "")
    zoom.value = 1; x = y = 0; $("use").disabled = false; draw()
  }
  const at = (e) => { const r = stage.getBoundingClientRect(); return [(e.clientX - r.x - r.width / 2) / r.width, (e.clientY - r.y - r.height / 2) / r.width] }
  const fingers = new Map()
  stage.onpointerdown = (e) => { stage.setPointerCapture(e.pointerId); fingers.set(e.pointerId, at(e)) }
  stage.onpointerup = stage.onpointercancel = (e) => fingers.delete(e.pointerId)
  stage.onpointermove = (e) => {
    const was = fingers.get(e.pointerId), now = at(e)
    if (!was) return
    const other = [...fingers].find(([id]) => id !== e.pointerId)?.[1]
    fingers.set(e.pointerId, now)
    const part = other ? 2 : 1
    x += (now[0] - was[0]) / part; y += (now[1] - was[1]) / part
    if (other) { const far = (p) => Math.hypot(p[0] - other[0], p[1] - other[1]) || 0.01; scale(zoom.value * far(now) / far(was), (now[0] + other[0]) / 2, (now[1] + other[1]) / 2) } else draw()
  }
  stage.onwheel = (e) => { e.preventDefault(); scale(zoom.value * Math.exp(-e.deltaY / 400), ...at(e)) }
  stage.onkeydown = (e) => {
    const step = { ArrowLeft: [-0.02, 0], ArrowRight: [0.02, 0], ArrowUp: [0, -0.02], ArrowDown: [0, 0.02] }[e.key]
    if (step) { x += step[0]; y += step[1]; draw() } else if (e.key === "+" || e.key === "=") scale(zoom.value * 1.1); else if (e.key === "-") scale(zoom.value / 1.1); else return
    e.preventDefault()
  }
  let last = 1
  zoom.onpointerdown = zoom.onkeydown = () => { last = Number(zoom.value) }
  zoom.oninput = () => { const to = zoom.value; zoom.value = last; scale(to); last = Number(zoom.value) }
  $("other").onclick = () => $("file").click()
  $("file").onchange = () => { const file = $("file").files[0]; $("file").value = ""; if (file) load(file) }
  const cut = () => {
    const [w, h] = size(), wide = Math.max(1, Math.round(Math.min(most, img.naturalWidth / w))), paper = document.createElement("canvas")
    paper.width = wide; paper.height = Math.max(1, Math.round(wide / ratio))
    const pen = paper.getContext("2d")
    pen.fillStyle = "#fff"; pen.fillRect(0, 0, paper.width, paper.height); pen.imageSmoothingQuality = "high"
    pen.drawImage(img, (0.5 + x - w / 2) * wide, paper.height / 2 + (y - h / 2) * wide, w * wide, h * wide)
    return new Promise((done) => paper.toBlob((blob) => done(new File([blob], name + ".jpg", { type: "image/jpeg" })), "image/jpeg", 0.9))
  }
  document.body.append(host)
  const watch = new ResizeObserver(() => img.naturalWidth && draw())
  try {
    return await new Promise((done, wrong) => {
      box.onclose = () => done(null)
      $("no").onclick = () => done(null)
      $("use").onclick = () => { $("use").disabled = true; cut().then(done, wrong) }
      for (const kind of ["change", "input", "drop", "dragover"]) box.addEventListener(kind, (e) => e.stopPropagation()) // not for the page behind it
      box.showModal(); watch.observe(stage); load(source)
    })
  } finally { watch.disconnect(); host.remove(); if (old) URL.revokeObjectURL(old) }
}

// field: a file field whose picture is cut before take(file) gets it; now() = the address of the picture of today, a click opens that one again.
export function field(input, options, now, take) {
  const own = (url) => url && new URL(url, location.href).origin === location.origin
  input.parentNode.addEventListener("click", async (e) => {
    const url = now()
    if (input.disabled || !own(url) || e.target.closest("[popovertarget]")) return
    e.preventDefault()
    const file = await crop(url, options)
    if (file) take(file)
  })
  input.addEventListener("change", async () => {
    const chosen = input.files[0]
    input.value = ""
    const file = chosen && await crop(chosen, options)
    if (chosen) file ? take(file) : take(null)
  })
}
