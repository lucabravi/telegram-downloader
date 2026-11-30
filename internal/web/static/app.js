// Parti comuni alle pagine.

export const sources = {telegram: "Telegram", animeunity: "AnimeUnity", streamingcommunity: "StreamingCommunity"};

export function element(tag, attributes = {}, ...children) {
  const node = document.createElement(tag);
  for (const [name, value] of Object.entries(attributes)) {
    if (name === "class") node.className = value;
    else if (name.startsWith("on")) node.addEventListener(name.slice(2), value);
    else if (value !== false && value != null) node.setAttribute(name, value === true ? "" : value);
  }
  node.append(...children.filter((child) => child !== null && child !== ""));
  return node;
}

export function bytes(value) {
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let unit = 0;
  while (value >= 1024 && unit < units.length - 1) { value /= 1024; unit += 1; }
  return `${value.toLocaleString("it", {maximumFractionDigits: unit > 2 ? 2 : unit ? 1 : 0})} ${units[unit]}`;
}

export function duration(seconds) {
  if (seconds < 60) return `${Math.max(1, Math.round(seconds))} s`;
  if (seconds < 3600) return `${Math.floor(seconds / 60)} min ${Math.round(seconds % 60)} s`;
  return `${Math.floor(seconds / 3600)} h ${Math.floor((seconds % 3600) / 60)} min`;
}

export function moment(seconds) {
  return new Date(seconds * 1000).toLocaleString("it", {day: "2-digit", month: "2-digit", hour: "2-digit", minute: "2-digit"});
}

// Il nome in evidenza, la cartella sotto.
export function fileName(path) {
  const cut = path.lastIndexOf("/");
  return element("div", {class: "file-name"}, element("strong", {}, path.slice(cut + 1)), cut > 0 ? element("small", {}, path.slice(0, cut)) : "");
}

export async function request(path, options) {
  const response = await fetch(path, options);
  if (response.ok) return response.status === 204 ? null : response.json();
  const body = await response.json().catch(() => ({}));
  throw new Error(body.error || "Il server non risponde correttamente.");
}

export const post = (path, body) => request(path, {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(body)});

export function alertMessage(text, kind = "danger") {
  const box = element("div", {class: `alert alert-${kind} alert-dismissible`, role: "alert"}, text,
    element("button", {type: "button", class: "btn-close", "aria-label": "Chiudi", onclick: () => box.remove()}));
  document.getElementById("alerts").replaceChildren(box);
}

// Un pulsante che esegue un'azione su un download, chiedendo conferma se c'è una domanda.
export function action(id, name, label, icon, style, done, question = "") {
  const button = element("button", {type: "button", class: `btn btn-sm ${style}`, onclick: async () => {
    if (question && !confirm(question)) return;
    button.disabled = true;
    try {
      await request(`/api/downloads/${id}/${name}`, {method: "POST"});
    } catch (error) {
      alertMessage(error.message);
    }
    button.disabled = false;
    done();
  }}, element("i", {class: `bi ${icon}`, "aria-hidden": "true"}), ` ${label}`);
  return button;
}
