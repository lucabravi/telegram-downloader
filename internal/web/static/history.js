import {action, alertMessage, bytes, duration, element, fileName, moment, request, sources} from "./app.js";

const states = {completed: ["good", "Riuscito"], failed: ["bad", "Non riuscito"], stopped: ["warn", "Fermato"]};
const form = document.getElementById("filters");
const open = new Set();
let auto = new Set();
let page = 1;
let latest = 0;
let view = "list";

const initial = new URLSearchParams(location.search);
for (const field of form.elements) if (initial.has(field.name)) field.value = initial.get(field.name);
page = Math.max(1, Number(initial.get("page")) || 1);

view = initial.get("view") === "folders" ? "folders" : "list";

const fileLabel = (count) => `${count} file`;
const badge = (item) => {
  const [style, label] = states[item.state] || ["", item.state];
  return element("span", {class: `status ${item.missing ? "" : style}`}, item.missing ? "Non più presente" : label);
};
const actions = (item) => item.state === "completed" ? "" : element("div", {class: "row-actions"},
  action(item.id, "retry", "Riprova", "bi-arrow-repeat", "btn-soft", load),
  item.state === "stopped" || item.state === "failed" ? action(item.id, "delete", "Cancella", "bi-trash", "btn-outline-danger", load, "Cancellare questo download dalla cronologia?") : "");
const filters = () => new URLSearchParams([...new FormData(form)].filter(([, value]) => value));

function row(item) {
  return element("tr", {},
    element("td", {class: "cell-block"}, fileName(item.path)),
    element("td", {"data-label": "Esito"}, badge(item), item.error ? element("small", {class: "cell-note"}, item.error) : ""),
    element("td", {"data-label": "Origine"}, sources[item.source] || item.source),
    element("td", {"data-label": "Dimensione"}, item.size ? bytes(item.size) : "n/d"),
    element("td", {"data-label": "Concluso"}, moment(item.finished)),
    element("td", {"data-label": "Durata"}, item.started ? duration(item.finished - item.started) : "–"),
    element("td", {class: "cell-action"}, actions(item)));
}

// Da elenco di percorsi ad albero: ogni cartella somma le sue sottocartelle.
function treeOf(folders) {
  const root = {path: "", name: "", own: 0, count: 0, failed: 0, bytes: 0, last: 0, children: new Map()};
  for (const folder of folders) {
    const steps = folder.path ? folder.path.split("/") : [];
    let node = root;
    const add = () => {
      node.count += folder.count; node.failed += folder.failed; node.bytes += folder.bytes; node.last = Math.max(node.last, folder.last);
    };
    add();
    for (const name of steps) {
      if (!node.children.has(name)) node.children.set(name, {path: node.path ? `${node.path}/${name}` : name, name, own: 0, count: 0, failed: 0, bytes: 0, last: 0, children: new Map()});
      node = node.children.get(name);
      add();
    }
    node.own = folder.count;
  }
  return root;
}

// I file di una cartella arrivano quando si apre, una pagina alla volta.
function filesOf(node) {
  const list = element("div", {class: "tree-files"});
  const more = element("button", {type: "button", class: "btn btn-sm btn-soft more-files", hidden: true}, "Mostra altri");
  let next = 1;
  async function fill() {
    const query = filters();
    query.set("folder", node.path);
    query.set("page", next);
    more.disabled = true;
    try {
      const result = await request(`/api/history?${query}`);
      list.append(...result.items.map((item) => element("div", {class: "tree-file"},
        element("div", {class: "tree-name"}, item.path.slice(item.path.lastIndexOf("/") + 1), item.error ? element("small", {class: "cell-note"}, item.error) : ""),
        element("span", {class: "tree-info"}, `${item.size ? `${bytes(item.size)} · ` : ""}${moment(item.finished)}`), badge(item), actions(item))));
      next += 1;
      more.hidden = next > result.pages;
    } catch (error) {
      alertMessage(error.message);
    }
    more.disabled = false;
  }
  more.addEventListener("click", fill);
  fill();
  return [list, more];
}

const byName = (left, right) => left.name.localeCompare(right.name, "it", {numeric: true});

function contentOf(node) {
  return [...[...node.children.values()].sort(byName).map(branch), ...(node.own ? filesOf(node) : [])];
}

function branch(node) {
  const info = element("span", {class: "tree-info"}, `${fileLabel(node.count)} · ${bytes(node.bytes)} · ${moment(node.last)}`,
    node.failed ? element("span", {class: "bad"}, ` · ${node.failed} ${node.failed === 1 ? "fallito" : "falliti"}`) : "");
  const rename = auto.has(node.path) ? element("button", {type: "button", class: "btn btn-sm btn-soft tree-rename", title: "Rinomina", "aria-label": `Rinomina ${node.name}`,
    onclick: (event) => { event.preventDefault(); renameFolder(node); }}, element("i", {class: "bi bi-pencil", "aria-hidden": "true"})) : "";
  const details = element("details", {}, element("summary", {}, element("i", {class: "bi bi-chevron-right", "aria-hidden": "true"}),
    element("i", {class: "bi bi-folder2", "aria-hidden": "true"}), element("span", {class: "tree-name"}, node.name), rename, info));
  let filled = false;
  const fill = () => {
    if (!filled) details.append(...contentOf(node));
    filled = true;
  };
  details.addEventListener("toggle", () => {
    if (details.open) { open.add(node.path); fill(); } else open.delete(node.path);
  });
  if (open.has(node.path)) { fill(); details.open = true; }
  return details;
}

const empty = () => element("div", {class: "empty-state"}, element("strong", {}, "Nessun download"),
  element("span", {}, filters().size ? "Prova a cambiare i filtri." : "I download conclusi compaiono qui."));

async function renameFolder(node) {
  const name = prompt("Nuovo nome della cartella", node.name)?.trim();
  if (!name || name === node.name) return;
  try {
    const {path} = await request("/api/folders/rename", {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({path: node.path, name})});
    for (const opened of [...open]) {
      if (opened === node.path || opened.startsWith(`${node.path}/`)) { open.delete(opened); open.add(path + opened.slice(node.path.length)); }
    }
  } catch (error) {
    alertMessage(error.message);
  }
  load();
}

function showFolders(result) {
  const {folders} = result;
  auto = new Set(result.auto);
  const tree = treeOf(folders);
  // Una cartella sola si apre da sé, come le poche trovate da una ricerca.
  for (let node = tree; node.children.size === 1 && !node.own;) { node = node.children.values().next().value; open.add(node.path); }
  if (form.elements.q.value && folders.length <= 20) {
    for (const {path} of folders) path.split("/").forEach((_, index, steps) => open.add(steps.slice(0, index + 1).join("/")));
  }
  document.getElementById("total").textContent = tree.count;
  document.getElementById("folders").replaceChildren(tree.count ? element("div", {class: "tree"}, ...contentOf(tree)) : empty());
}

function showList(result) {
  document.getElementById("total").textContent = result.total;
  document.getElementById("history").replaceChildren(...(result.items.length ? result.items.map(row) : [element("tr", {}, element("td", {colspan: 7, class: "cell-block"}, empty()))]));
  document.getElementById("pager").hidden = result.pages < 2;
  document.getElementById("page").textContent = `Pagina ${page} di ${result.pages}`;
  document.getElementById("previous").disabled = page <= 1;
  document.getElementById("next").disabled = page >= result.pages;
}

async function load() {
  const query = filters();
  const address = filters();
  if (view === "folders") address.set("view", view);
  else if (page > 1) { query.set("page", page); address.set("page", page); }
  history.replaceState(null, "", address.size ? `?${address}` : location.pathname);
  const turn = ++latest;
  try {
    const result = await request(`/api/${view === "folders" ? "folders" : "history"}?${query}`);
    if (turn !== latest) return;
    if (view === "list" && page > result.pages) { page = result.pages; load(); return; }
    for (const button of document.querySelectorAll("[data-view]")) {
      button.setAttribute("aria-pressed", button.dataset.view === view);
      button.classList.toggle("active", button.dataset.view === view);
    }
    document.getElementById("folders").hidden = view !== "folders";
    document.getElementById("list").hidden = view !== "list";
    if (view === "folders") showFolders(result); else showList(result);
  } catch (error) {
    if (turn === latest) alertMessage(error.message);
  }
}

for (const button of document.querySelectorAll("[data-view]")) {
  button.addEventListener("click", () => { view = button.dataset.view; load(); });
}

let typing = 0;
form.addEventListener("input", () => {
  page = 1;
  clearTimeout(typing);
  typing = setTimeout(load, 250);
});
form.addEventListener("submit", (event) => { event.preventDefault(); load(); });
document.getElementById("previous").addEventListener("click", () => { page -= 1; load(); });
document.getElementById("next").addEventListener("click", () => { page += 1; load(); });
load();
