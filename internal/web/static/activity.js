import {action, alertMessage, bytes, duration, element, fileName, moment, post, request, sources} from "./app.js";

const interval = 2000;
const shownWaiting = 100;
const cards = new Map();
let waitingKey = null;
let linksKey = "";
let timer = 0;
let busy = false;

const metric = (name, value) => { document.querySelector(`[data-metric="${name}"]`).textContent = value; };

// Le schede si aggiornano sul posto: la barra resta fluida e il pulsante non perde il fuoco.
function card(id) {
  const parts = {
    name: element("div"), source: element("span", {class: "badge bg-secondary"}), bar: element("div", {class: "progress-bar"}),
    left: element("span"), right: element("span"), error: element("p", {class: "download-error", hidden: true}),
  };
  parts.progress = element("div", {class: "progress", role: "progressbar", "aria-label": "Avanzamento", "aria-valuemin": 0, "aria-valuemax": 100}, parts.bar);
  parts.root = element("article", {class: "panel download-card"},
    element("div", {class: "download-head"}, parts.name, parts.source, action(id, "stop", "Ferma", "bi-stop-fill", "btn-outline-danger", update)),
    parts.progress, element("div", {class: "download-numbers"}, parts.left, parts.right), parts.error);
  return parts;
}

function fill(parts, item) {
  if (parts.path !== item.path) {
    parts.path = item.path;
    parts.name.replaceChildren(fileName(item.path));
    parts.source.textContent = sources[item.source] || item.source;
  }
  const known = item.size > 0 || item.percent > 0;
  parts.progress.classList.toggle("unknown", !known && !item.retrying);
  parts.bar.style.width = known ? `${item.percent}%` : "";
  if (known) parts.progress.setAttribute("aria-valuenow", Math.round(item.percent));
  else parts.progress.removeAttribute("aria-valuenow");
  parts.left.textContent = bytes(item.received) + (item.size > 0 ? ` di ${bytes(item.size)}` : "") + (known ? ` · ${item.percent.toLocaleString("it", {maximumFractionDigits: 1})}%` : "");
  const left = item.size > 0 && item.speed > 0 ? ` · ${duration((item.size - item.received) / item.speed)}` : "";
  parts.right.textContent = item.retrying ? "Nuovo tentativo tra poco" : `${bytes(item.speed)}/s${left}`;
  parts.error.hidden = !item.error;
  parts.error.textContent = item.error ? `Tentativi falliti: ${item.attempts}. ${item.error}` : "";
}

function renderLinks(links) {
  const key = JSON.stringify(links);
  if (key === linksKey) return;
  linksKey = key;
  document.getElementById("links-section").hidden = !links.length;
  document.getElementById("links").replaceChildren(...links.map((link) => element("article", {class: "panel download-card"},
    element("div", {class: "download-head"},
      element("div", {class: "file-name"}, element("strong", {}, link.address), element("small", {}, `${sources[link.source] || link.source} · ${moment(link.at)}`)),
      element("div", {class: "row-actions"},
        element("a", {class: "btn btn-sm btn-soft", href: `/add?${new URLSearchParams({link: link.address})}`}, element("i", {class: "bi bi-arrow-clockwise", "aria-hidden": "true"}), " Riprova"),
        element("button", {type: "button", class: "btn btn-sm btn-outline-danger", onclick: async (event) => {
          event.currentTarget.disabled = true;
          try { await post("/api/links/forget", {address: link.address}); } catch (error) { alertMessage(error.message); }
          linksKey = "";
          update();
        }}, element("i", {class: "bi bi-trash", "aria-hidden": "true"}), " Cancella"))),
    element("p", {class: "download-error"}, link.error))));
}

function render(status) {
  renderLinks(status.links);
  const connection = document.getElementById("connection");
  connection.className = `status ${status.online ? "good" : "bad"}`;
  connection.textContent = status.online ? "Telegram collegato" : "Telegram scollegato";
  metric("active", `${status.active.length}/${status.workers}`);
  metric("waiting", status.waiting.length);
  metric("speed", `${bytes(status.speed)}/s`);
  metric("day", status.day.completed);
  metric("bytes", bytes(status.day.bytes));
  metric("failed", status.day.failed);
  document.querySelector('[data-metric="failed"]').classList.toggle("text-danger", status.day.failed > 0);
  metric("disk", status.disk ? bytes(status.disk.free) : "n/d");
  document.title = status.active.length ? `(${status.active.length}) Telegram Downloader` : "Telegram Downloader";

  const list = document.getElementById("active");
  const present = new Set(status.active.map((item) => item.id));
  for (const [id, parts] of cards) {
    if (!present.has(id)) { parts.root.remove(); cards.delete(id); }
  }
  if (status.active.length) list.querySelector(".empty-state")?.remove();
  status.active.forEach((item, index) => {
    if (!cards.has(item.id)) cards.set(item.id, card(item.id));
    const parts = cards.get(item.id);
    fill(parts, item);
    if (list.children[index] !== parts.root) list.insertBefore(parts.root, list.children[index] || null);
  });
  if (!status.active.length && !list.querySelector(".empty-state")) {
    list.replaceChildren(element("div", {class: "panel empty-state"}, element("strong", {}, "Nessun download in corso"), element("span", {}, "Invia un file o un indirizzo al bot, oppure usa Aggiungi.")));
  }

  const key = status.waiting.map((item) => item.id).join();
  if (key === waitingKey) return;
  waitingKey = key;
  document.getElementById("waiting-section").hidden = !status.waiting.length;
  document.getElementById("waiting").replaceChildren(...status.waiting.slice(0, shownWaiting).map((item) => element("tr", {},
    element("td", {class: "cell-block"}, fileName(item.path)),
    element("td", {"data-label": "Origine"}, sources[item.source] || item.source),
    element("td", {"data-label": "Dimensione"}, item.size ? bytes(item.size) : "n/d"),
    element("td", {"data-label": "Aggiunto"}, moment(item.added)),
    element("td", {class: "cell-action"}, action(item.id, "stop", "Togli", "bi-x-lg", "btn-soft", update)))));
  const more = document.getElementById("waiting-more");
  more.hidden = status.waiting.length <= shownWaiting;
  more.textContent = `Altri ${status.waiting.length - shownWaiting} in coda.`;
}

async function update() {
  clearTimeout(timer);
  if (!busy) {
    busy = true;
    try {
      render(await request("/api/status"));
    } catch {
      const connection = document.getElementById("connection");
      connection.className = "status bad";
      connection.textContent = "Server non raggiungibile";
    }
    busy = false;
  }
  clearTimeout(timer);
  if (!document.hidden) timer = setTimeout(update, interval);
}

document.addEventListener("visibilitychange", () => { if (document.hidden) clearTimeout(timer); else update(); });
update();
