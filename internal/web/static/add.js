import {alertMessage, element, moment, post, request, sources} from "./app.js";

const form = document.getElementById("link-form");
const choice = document.getElementById("choice");
const submit = document.getElementById("submit");
let current = null;
let reading = 0;

const boxes = () => [...choice.querySelectorAll("input[data-key]")];
const checked = () => boxes().filter((box) => box.checked).map((box) => box.dataset.key);

function refresh() {
  for (const season of choice.querySelectorAll("details")) {
    const all = [...season.querySelectorAll("input[data-key]")];
    const on = all.filter((box) => box.checked).length;
    const whole = season.querySelector("input[data-season]");
    whole.checked = on === all.length;
    whole.indeterminate = on > 0 && on < all.length;
    season.querySelector(".tree-info").textContent = `${on} di ${all.length}`;
  }
  const count = current.movie ? 1 : checked().length;
  const follow = choice.elements.follow.checked;
  submit.disabled = !count && !follow;
  submit.textContent = current.movie ? "Scarica il film" : !count && follow ? "Segui soltanto" : `Scarica ${count} ${count === 1 ? "episodio" : "episodi"}`;
}

function season(number, episodes, open) {
  const whole = element("input", {type: "checkbox", class: "form-check-input", "data-season": true, "aria-label": `Tutta la stagione ${number}`, onclick: (event) => event.stopPropagation()});
  const details = element("details", {open},
    element("summary", {}, element("i", {class: "bi bi-chevron-right", "aria-hidden": "true"}), whole, element("span", {class: "tree-name"}, `Stagione ${number}`), element("span", {class: "tree-info"})),
    element("div", {class: "episode-grid"}, ...episodes.map((episode) => element("label", {class: "form-check episode"},
      element("input", {type: "checkbox", class: "form-check-input", "data-key": episode.key}), element("span", {class: "form-check-label"}, episode.number)))));
  whole.addEventListener("change", () => {
    for (const box of details.querySelectorAll("input[data-key]")) box.checked = whole.checked;
    refresh();
  });
  return details;
}

function show(plan) {
  current = plan;
  document.getElementById("choice-name").textContent = plan.name;
  document.getElementById("choice-source").textContent = sources[plan.source] || plan.source;
  const groups = Map.groupBy(plan.episodes, (episode) => episode.season);
  document.getElementById("seasons").className = "tree seasons";
  document.getElementById("seasons").replaceChildren(...(plan.movie ? [] : [...groups].map(([number, episodes]) => season(number, episodes, groups.size === 1))));
  choice.elements.dir.replaceChildren(element("option", {value: ""}, `Automatica (${plan.base})`),
    ...plan.folders.filter((folder) => folder !== plan.base).map((folder) => element("option", {value: folder}, folder)));
  document.getElementById("follow").hidden = plan.movie || plan.followed;
  choice.elements.follow.checked = false;
  choice.hidden = false;
  refresh();
  document.getElementById("choice-name").focus();
}

async function read(address) {
  const turn = ++reading;
  const button = form.querySelector("button");
  button.disabled = true;
  button.querySelector("span").textContent = "Lettura…";
  choice.hidden = true;
  document.getElementById("alerts").replaceChildren();
  try {
    const plan = await post("/api/links/resolve", {address});
    if (turn === reading) show(plan);
  } catch (error) {
    alertMessage(error.message);
  }
  button.disabled = false;
  button.querySelector("span").textContent = "Leggi";
}

form.addEventListener("submit", (event) => {
  event.preventDefault();
  read(form.elements.address.value.trim());
});

choice.addEventListener("change", refresh);
choice.addEventListener("submit", async (event) => {
  event.preventDefault();
  submit.disabled = true;
  const keys = current.movie ? current.episodes.map((episode) => episode.key) : checked();
  try {
    await post("/api/links/add", {id: current.id, keys, dir: choice.elements.dir.value, follow: choice.elements.follow.checked});
    choice.hidden = true;
    form.reset();
    alertMessage(keys.length ? `${current.name}: la messa in coda è cominciata. La trovi in Attività.` : `${current.name}: serie seguita.`, "success");
    setTimeout(loadFollows, 500);
  } catch (error) {
    alertMessage(error.message);
    submit.disabled = false;
  }
});

function followButton(label, icon, style, path, id, question = "") {
  return element("button", {type: "button", class: `btn btn-sm ${style}`, onclick: async (event) => {
    if (question && !confirm(question)) return;
    event.currentTarget.disabled = true;
    try { await post(path, {id}); } catch (error) { alertMessage(error.message); }
    loadFollows();
  }}, element("i", {class: `bi ${icon}`, "aria-hidden": "true"}), ` ${label}`);
}

async function loadFollows() {
  try {
    const follows = await request("/api/follows");
    document.getElementById("follows").replaceChildren(...(follows.length ? follows.map((follow) => element("article", {class: "panel download-card"},
      element("div", {class: "download-head"},
        element("div", {class: "file-name"}, element("strong", {}, follow.name),
          element("small", {}, `${sources[follow.source] || follow.source} · ${follow.dir} · episodi noti: ${follow.seen} · controllata ${moment(follow.checked)}`)),
        element("div", {class: "row-actions"},
          followButton("Controlla ora", "bi-arrow-clockwise", "btn-soft", "/api/follows/check", follow.id),
          followButton("Smetti", "bi-bell-slash", "btn-outline-danger", "/api/follows/remove", follow.id, `Smettere di seguire «${follow.name}»?`))),
      follow.error ? element("p", {class: "download-error"}, follow.error) : "")) :
      [element("div", {class: "panel empty-state"}, element("strong", {}, "Nessuna serie seguita"), element("span", {}, "Leggi l'indirizzo di una serie e scegli Segui."))]));
  } catch (error) {
    alertMessage(error.message);
  }
}

loadFollows();
const link = new URLSearchParams(location.search).get("link");
if (link) {
  form.elements.address.value = link;
  history.replaceState(null, "", "/add");
  read(link);
}
