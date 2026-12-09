"use strict";

const $ = (id) => document.getElementById(id);

async function api(path, options = {}) {
  const res = await fetch(`/api${path}`, { credentials: "same-origin", ...options });
  if (!res.ok) {
    const body = await res.json().catch(() => ({}));
    const err = new Error(body.message || res.statusText);
    err.status = res.status;
    throw err;
  }
  return res.status === 204 ? null : res.json();
}

const sendJSON = (method) => (path, body) => api(path, {
  method,
  headers: { "Content-Type": "application/json" },
  body: JSON.stringify(body),
});
const postJSON = sendJSON("POST");
const putJSON = sendJSON("PUT");
const deleteJSON = sendJSON("DELETE");

function el(tag, props = {}, ...children) {
  const e = document.createElement(tag);
  Object.assign(e, props);
  e.append(...children.filter((c) => c !== null && c !== undefined));
  return e;
}

const callbackPath = "/auth/login";
let features = {};

async function start() {
  const params = new URLSearchParams(location.search);
  if (location.pathname === callbackPath && (params.has("code") || params.has("error"))) {
    const url = location.href;
    history.replaceState(null, "", "/");
    try {
      await postJSON("/oauth/callback", { url });
    } catch (err) {
      return showLogin(err.message);
    }
  }

  try {
    await api("/users/me");
  } catch (err) {
    if (err.status !== 401) throw err;
    return showLogin();
  }
  features = await api("/server/features");
  $("toolbar").hidden = false;
  $("nav").hidden = false;
  document.querySelector('[data-view="people"]').hidden = !features.facialRecognition;
  document.querySelector('[data-view="duplicates"]').hidden = !features.duplicateDetection;
  document.querySelector('[data-view="map"]').hidden = !features.map;
  $("search-mode").querySelector('[value="smart"]').disabled = !features.smartSearch;
  $("search-mode").querySelector('[value="ocr"]').disabled = !features.ocr;
  if (!features.smartSearch) $("search-mode").value = features.ocr ? "ocr" : "filename";
  window.addEventListener("hashchange", route);
  route();
  pollAnalysis();
}

async function showLogin(error = "") {
  document.querySelectorAll(".view").forEach((v) => { v.hidden = true; });
  $("toolbar").hidden = true;
  $("nav").hidden = true;
  const [config, serverFeatures] = await Promise.all([api("/server/config"), api("/server/features")]);
  if (serverFeatures.oauthAutoLaunch && !error) return login();
  $("login-button").textContent = config.oauthButtonText || "Log in";
  $("auth-error").textContent = error;
  $("login").hidden = false;
}

async function login() {
  try {
    const res = await postJSON("/oauth/authorize", { redirectUri: location.origin + callbackPath });
    location.href = res.url;
  } catch (err) {
    $("auth-error").textContent = err.message;
    $("login").hidden = false;
  }
}

$("login-button").addEventListener("click", login);

$("logout").addEventListener("click", async () => {
  await postJSON("/auth/logout", {});
  location.reload();
});

let currentView = "";

function route() {
  closeViewer();
  const [path, query = ""] = location.hash.replace(/^#/, "").split("?");
  const parts = path.split("/").filter(Boolean);
  const params = new URLSearchParams(query);
  let view = "timeline";
  if (parts[0] === "search") view = "search";
  else if (parts[0] === "people" && parts[1]) view = "person";
  else if (parts[0] === "people") view = "people";
  else if (parts[0] === "duplicates") view = "duplicates";
  else if (parts[0] === "albums" && parts[1]) view = "album";
  else if (parts[0] === "albums") view = "albums";
  else if (parts[0] === "map") view = "map";
  else if (parts[0] === "shared") view = "shared";

  currentView = view;
  document.querySelectorAll(".view").forEach((v) => { v.hidden = v.id !== `view-${view}`; });
  const section = { person: "people", album: "albums" }[view] || view;
  document.querySelectorAll("#nav a").forEach((a) => {
    a.classList.toggle("active", a.dataset.view === section);
  });

  if (view === "timeline" && !$("timeline").childElementCount) showTimeline();
  if (view === "search") showSearch(params);
  if (view === "people") showPeople();
  if (view === "person") showPerson(parts[1]);
  if (view === "duplicates") showDuplicates();
  if (view === "albums") showAlbums().catch(showError);
  if (view === "album") showAlbum(parts[1]);
  if (view === "shared") showSharedLinks().catch(showError);
  if (view === "map") showMap(params).catch((err) => { $("map-message").textContent = err.message; });
}

async function pollAnalysis() {
  const status = $("analysis-status");
  try {
    const st = await api("/server/analysis");
    const models = Object.entries(st.models).filter(([, name]) => name).map(([kind, name]) => `${kind}: ${name}`);
    status.className = "";
    if (!st.enabled) {
      status.textContent = "ML off";
      status.title = "Machine learning is disabled: ONNX Runtime was not found or every model is turned off";
    } else if (st.loading) {
      status.textContent = "Loading models…";
      status.title = "Machine learning models are downloading or loading";
      status.className = "busy";
    } else if (!models.length) {
      status.textContent = "ML unavailable";
      status.title = "No machine learning models could be loaded; see the server log";
    } else if (st.pending > 0) {
      status.textContent = `Analysing · ${st.pending.toLocaleString()} left`;
      status.title = models.join("\n");
      status.className = "busy";
    } else {
      status.textContent = "ML ready";
      status.title = models.join("\n");
    }
  } catch (err) {
    console.error("Unable to fetch analysis status", err);
  }
  setTimeout(pollAnalysis, document.hidden ? 120000 : 15000);
}

const gap = 4;

function assetFromDTO(a) {
  return {
    id: a.id,
    ratio: a.width && a.height ? a.width / a.height : 1,
    isImage: a.type === "IMAGE",
    duration: a.duration,
  };
}

function makeTile(asset, list) {
  const tile = el("div", { className: "tile" },
    el("img", { loading: "lazy", alt: "", src: `/api/assets/${asset.id}/thumbnail?size=thumbnail` }));
  tile.dataset.ratio = asset.ratio;
  if (asset.isImage === false) {
    tile.append(el("span", { className: "badge", textContent: `▶ ${formatDuration(asset.duration)}` }));
  }
  tile.addEventListener("click", () => openViewer(asset.id, list));
  return tile;
}

// Packs tiles into rows that exactly fill the grid width, scaling each row's height to fit.
function layoutGrid(grid) {
  const width = grid.clientWidth;
  const target = parseInt(getComputedStyle(document.documentElement).getPropertyValue("--row-height"), 10);
  const tiles = [...grid.querySelectorAll(":scope > .tile")];
  let row = [];
  let ratioSum = 0;
  const place = (height) => {
    for (const t of row) {
      t.style.height = `${height}px`;
      t.style.width = `${Math.floor(t.dataset.ratio * height * 100) / 100}px`;
    }
    row = [];
    ratioSum = 0;
  };
  for (const tile of tiles) {
    row.push(tile);
    ratioSum += parseFloat(tile.dataset.ratio);
    const available = width - gap * (row.length - 1);
    if (ratioSum * target >= available) place(available / ratioSum);
  }
  place(target);
}

let resizeTimer;
window.addEventListener("resize", () => {
  clearTimeout(resizeTimer);
  resizeTimer = setTimeout(() => document.querySelectorAll(".grid").forEach(layoutGrid), 100);
});

function formatDuration(ms) {
  if (ms == null) return "";
  const total = Math.round(ms / 1000);
  const h = Math.floor(total / 3600);
  const m = Math.floor(total / 60) % 60;
  const s = String(total % 60).padStart(2, "0");
  return h ? `${h}:${String(m).padStart(2, "0")}:${s}` : `${m}:${s}`;
}

// fetchPage(next) returns { assets, next }.
function pagedGrid(grid, moreButton, fetchPage, onFirstPage) {
  const assets = [];
  let next = null;
  let token = {};
  grid.replaceChildren();
  moreButton.hidden = true;
  const load = async () => {
    const mine = token;
    moreButton.disabled = true;
    const page = await fetchPage(next);
    if (mine !== token) return;
    const added = page.assets.map(assetFromDTO);
    assets.push(...added);
    grid.append(...added.map((a) => makeTile(a, () => assets)));
    layoutGrid(grid);
    next = page.next;
    moreButton.hidden = next == null;
    moreButton.disabled = false;
    if (onFirstPage && assets.length === added.length) onFirstPage(assets.length, next != null);
  };
  moreButton.onclick = () => load().catch(showError);
  return {
    load,
    cancel: () => { token = null; },
  };
}

function showError(err) {
  console.error(err);
  alert(err.message);
}

let timelineAssets = [];
const monthFormat = new Intl.DateTimeFormat(undefined, { year: "numeric", month: "long", timeZone: "UTC" });

const bucketObserver = new IntersectionObserver((entries) => {
  for (const entry of entries) {
    if (entry.isIntersecting) {
      bucketObserver.unobserve(entry.target);
      loadBucket(entry.target);
    }
  }
}, { rootMargin: "1000px 0px" });

async function showTimeline() {
  const timeline = $("timeline");
  timeline.replaceChildren();
  timelineAssets = [];

  const buckets = await api("/timeline/buckets");
  $("empty").hidden = buckets.length > 0;
  const rowHeight = parseInt(getComputedStyle(document.documentElement).getPropertyValue("--row-height"), 10);
  const perRow = Math.max(1, Math.floor(timeline.clientWidth / (rowHeight * 1.2)));

  for (const bucket of buckets) {
    const section = el("section", { className: "month" },
      el("h2", { textContent: `${monthFormat.format(new Date(bucket.timeBucket))} · ${bucket.count}` }));
    section.dataset.bucket = bucket.timeBucket;
    const grid = el("div", { className: "grid" });
    grid.style.minHeight = `${Math.ceil(bucket.count / perRow) * (rowHeight + 4)}px`;
    section.append(grid);
    timeline.append(section);
    bucketObserver.observe(section);
  }
}

async function loadBucket(section) {
  const data = await api(`/timeline/bucket?timeBucket=${encodeURIComponent(section.dataset.bucket)}`);
  const grid = section.querySelector(".grid");
  const assets = data.id.map((id, i) => ({
    id,
    ratio: data.ratio[i] || 1,
    isImage: data.isImage[i],
    duration: data.duration[i],
    bucket: section.dataset.bucket,
  }));

  grid.append(...assets.map((a) => makeTile(a, () => timelineAssets)));
  layoutGrid(grid);
  grid.style.minHeight = "";

  // Buckets can load out of order; keep the navigation list in timeline order.
  const order = [...document.querySelectorAll(".month")].map((s) => s.dataset.bucket);
  timelineAssets = [...timelineAssets, ...assets].sort((a, b) => order.indexOf(a.bucket) - order.indexOf(b.bucket));
}

let searchPager = null;

function showSearch(params) {
  const mode = params.get("mode") || $("search-mode").value;
  const q = params.get("q") || "";
  if ($("search-mode").querySelector(`[value="${mode}"]:not(:disabled)`)) $("search-mode").value = mode;
  $("search-query").value = q;
  $("search-message").textContent = "";
  searchPager?.cancel();
  if (!q) {
    $("search-results").replaceChildren();
    $("search-more").hidden = true;
    $("search-query").focus();
    return;
  }
  const m = $("search-mode").value;
  searchPager = pagedGrid($("search-results"), $("search-more"), async (next) => {
    if (m === "smart") {
      const page = next ? Number(next) : 1;
      const res = await postJSON("/search/smart", { query: q, page, size: 100 });
      return { assets: res.assets.items, next: res.assets.nextPage };
    }
    const body = { size: 100, ...(next ? { cursor: next } : {}) };
    if (m === "ocr") body.ocr = q;
    else body.originalFileName = q;
    const res = await postJSON("/search/metadata", body);
    return { assets: res.assets.items, next: res.assets.nextCursor };
  }, (count, more) => {
    $("search-message").textContent = count ? (more ? "" : `${count} result${count === 1 ? "" : "s"}`) : "No results";
  });
  searchPager.load().catch((err) => {
    $("search-message").textContent = err.status === 503
      ? "Smart search is still loading its models; try again shortly."
      : err.message;
  });
}

$("search-form").addEventListener("submit", (e) => {
  e.preventDefault();
  const q = $("search-query").value.trim();
  const params = new URLSearchParams({ mode: $("search-mode").value, q });
  const hash = `#/search?${params}`;
  if (location.hash === hash) route();
  else location.hash = hash;
});

function personThumb(p) {
  return `/api/people/${p.id}/thumbnail?v=${encodeURIComponent(p.updatedAt || "")}`;
}

async function showPeople() {
  const list = $("people-list");
  const withHidden = $("people-hidden").checked;
  const res = await api(`/people?withHidden=${withHidden}&size=1000`);
  $("people-message").textContent = res.people.length
    ? ""
    : "No people yet. People appear once enough photos of the same face have been analysed.";
  list.replaceChildren(...res.people.map((p) => {
    const card = el("a", { className: "person", href: `#/people/${p.id}` },
      el("img", { className: "face", loading: "lazy", alt: "", src: personThumb(p) }),
      el("span", { className: p.name ? "" : "unnamed", textContent: p.name || "Add a name" }));
    card.classList.toggle("hidden-person", p.isHidden);
    return card;
  }));
}

$("people-hidden").addEventListener("change", showPeople);

let personPager = null;
let currentPerson = null;

async function showPerson(id) {
  personPager?.cancel();
  $("person-assets").replaceChildren();
  let p;
  try {
    p = await api(`/people/${id}`);
  } catch (err) {
    $("person-count").textContent = err.message;
    return;
  }
  currentPerson = p;
  renderPersonHeader(p);
  api(`/people/${id}/statistics`).then((s) => {
    $("person-count").textContent = `${s.assets} photo${s.assets === 1 ? "" : "s"}`;
  }).catch(() => {});
  personPager = pagedGrid($("person-assets"), $("person-more"), async (next) => {
    const res = await postJSON("/search/metadata", { personIds: [id], size: 250, ...(next ? { cursor: next } : {}) });
    return { assets: res.assets.items, next: res.assets.nextCursor };
  });
  personPager.load().catch(showError);
}

function renderPersonHeader(p) {
  $("person-thumb").src = personThumb(p);
  $("person-name").value = p.name;
  $("person-hide").textContent = p.isHidden ? "Unhide" : "Hide";
}

async function updatePerson(changes) {
  if (!currentPerson) return;
  try {
    currentPerson = await putJSON(`/people/${currentPerson.id}`, changes);
    renderPersonHeader(currentPerson);
  } catch (err) {
    showError(err);
  }
}

$("person-name").addEventListener("change", (e) => updatePerson({ name: e.target.value.trim() }));
$("person-name").addEventListener("keydown", (e) => { if (e.key === "Enter") e.target.blur(); });
$("person-hide").addEventListener("click", () => updatePerson({ isHidden: !currentPerson.isHidden }));

function albumThumb(album) {
  return album.albumThumbnailAssetId ? `/api/assets/${album.albumThumbnailAssetId}/thumbnail?size=thumbnail` : "";
}

function formatDateRange(album) {
  if (!album.startDate) return "";
  const fmt = (d) => new Date(d).toLocaleDateString(undefined, { timeZone: "UTC", dateStyle: "medium" });
  const start = fmt(album.startDate), end = fmt(album.endDate);
  return start === end ? start : `${start} – ${end}`;
}

function countLabel(n) {
  return `${n} item${n === 1 ? "" : "s"}`;
}

async function showAlbums() {
  const albums = await api("/albums");
  $("albums-message").textContent = albums.length ? "" : "No albums yet.";
  $("albums-list").replaceChildren(...albums.map((a) => {
    const thumb = albumThumb(a);
    return el("a", { className: "album", href: `#/albums/${a.id}` },
      thumb ? el("img", { loading: "lazy", alt: "", src: thumb }) : el("div", { className: "placeholder" }),
      el("span", { className: "name", textContent: a.albumName || "Untitled" }),
      el("span", { className: "sub", textContent: countLabel(a.assetCount) }));
  }));
}

async function createAlbum(assetIds = []) {
  const name = prompt("Album name");
  if (name === null) return null;
  return postJSON("/albums", { albumName: name.trim(), assetIds });
}

$("album-new").addEventListener("click", async () => {
  try {
    const album = await createAlbum();
    if (album) location.hash = `#/albums/${album.id}`;
  } catch (err) {
    showError(err);
  }
});

let albumPager = null;
let currentAlbum = null;

async function showAlbum(id) {
  albumPager?.cancel();
  $("album-assets").replaceChildren();
  $("album-more").hidden = true;
  try {
    currentAlbum = await api(`/albums/${id}`);
  } catch (err) {
    currentAlbum = null;
    $("album-count").textContent = err.message;
    return;
  }
  renderAlbumHeader(currentAlbum);
  const order = currentAlbum.order;
  albumPager = pagedGrid($("album-assets"), $("album-more"), async (next) => {
    const res = await postJSON("/search/metadata", { albumIds: [id], order, size: 250, ...(next ? { cursor: next } : {}) });
    return { assets: res.assets.items, next: res.assets.nextCursor };
  });
  albumPager.load().catch(showError);
}

function renderAlbumHeader(a) {
  $("album-name").value = a.albumName;
  $("album-description").value = a.description;
  $("album-order").value = a.order;
  $("album-count").textContent = [countLabel(a.assetCount), formatDateRange(a)].filter(Boolean).join(" · ");
}

async function updateAlbum(changes) {
  if (!currentAlbum) return;
  try {
    currentAlbum = await sendJSON("PATCH")(`/albums/${currentAlbum.id}`, changes);
    renderAlbumHeader(currentAlbum);
  } catch (err) {
    showError(err);
  }
}

for (const id of ["album-name", "album-description"]) {
  $(id).addEventListener("keydown", (e) => { if (e.key === "Enter") e.target.blur(); });
}
$("album-name").addEventListener("change", (e) => updateAlbum({ albumName: e.target.value.trim() }));
$("album-description").addEventListener("change", (e) => updateAlbum({ description: e.target.value.trim() }));
$("album-order").addEventListener("change", async (e) => {
  await updateAlbum({ order: e.target.value });
  if (currentAlbum) showAlbum(currentAlbum.id);
});
$("album-delete").addEventListener("click", async () => {
  if (!currentAlbum || !confirm(`Delete the album "${currentAlbum.albumName}"? The photos in it are kept.`)) return;
  try {
    await deleteJSON(`/albums/${currentAlbum.id}`, {});
    location.hash = "#/albums";
  } catch (err) {
    showError(err);
  }
});

$("album-share").addEventListener("click", () => {
  if (currentAlbum) openShareDialog({ type: "ALBUM", albumId: currentAlbum.id }, `Share "${currentAlbum.albumName || "Untitled"}"`);
});

let shareBase = null;

async function shareURL(link) {
  if (shareBase === null) {
    const config = await api("/server/config").catch(() => ({}));
    shareBase = config.externalDomain || location.origin;
  }
  return link.slug ? `${shareBase}/s/${encodeURIComponent(link.slug)}` : `${shareBase}/share/${encodeURIComponent(link.key)}`;
}

let shareRequest = null;

function openShareDialog(request, heading) {
  shareRequest = request;
  $("share-heading").textContent = heading;
  $("share-form").reset();
  $("share-error").textContent = "";
  $("share-result").hidden = true;
  $("share-create").hidden = false;
  for (const id of ["share-description", "share-expiry", "share-password", "share-download", "share-metadata"]) {
    $(id).disabled = false;
  }
  $("share-dialog").showModal();
}

$("share-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  $("share-error").textContent = "";
  const seconds = Number($("share-expiry").value);
  const body = {
    ...shareRequest,
    description: $("share-description").value.trim() || null,
    password: $("share-password").value || null,
    expiresAt: seconds ? new Date(Date.now() + seconds * 1000).toISOString() : null,
    allowDownload: $("share-download").checked,
    showMetadata: $("share-metadata").checked,
  };
  try {
    const link = await postJSON("/shared-links", body);
    $("share-url").value = await shareURL(link);
    $("share-result").hidden = false;
    $("share-create").hidden = true;
    for (const id of ["share-description", "share-expiry", "share-password", "share-download", "share-metadata"]) {
      $(id).disabled = true;
    }
    $("share-url").select();
  } catch (err) {
    $("share-error").textContent = err.message;
  }
});
$("share-cancel").addEventListener("click", () => $("share-dialog").close());
$("share-copy").addEventListener("click", () => copyText($("share-url").value, $("share-copy")));

async function copyText(text, button) {
  try {
    await navigator.clipboard.writeText(text);
    const label = button.textContent;
    button.textContent = "Copied";
    setTimeout(() => { button.textContent = label; }, 1500);
  } catch {
    prompt("Copy this link", text);
  }
}

async function showSharedLinks() {
  const links = await api("/shared-links");
  $("shared-message").textContent = links.length ? "" : "No shared links. Create one from an album or a photo's details.";
  const rows = await Promise.all(links.map(async (link) => {
    const url = await shareURL(link);
    const title = link.type === "ALBUM" ? `Album: ${link.album?.albumName || "Untitled"}` : countLabel(link.assets.length);
    const expired = link.expiresAt && new Date(link.expiresAt) <= new Date();
    const notes = [
      link.expiresAt ? `${expired ? "Expired" : "Expires"} ${new Date(link.expiresAt).toLocaleString()}` : "Never expires",
      link.password ? "Password protected" : null,
      link.allowDownload ? "Downloads allowed" : "No downloads",
      link.showMetadata ? "Shows metadata" : "Hides metadata",
    ].filter(Boolean).join(" · ");
    const copy = el("button", { type: "button", textContent: "Copy link" });
    copy.addEventListener("click", () => copyText(url, copy));
    const remove = el("button", { type: "button", textContent: "Delete" });
    remove.addEventListener("click", async () => {
      if (!confirm("Delete this link? Anyone with it will lose access.")) return;
      try {
        await deleteJSON(`/shared-links/${link.id}`, {});
        showSharedLinks().catch(showError);
      } catch (err) {
        showError(err);
      }
    });
    const thumbID = link.type === "ALBUM" ? link.album?.albumThumbnailAssetId : link.assets[0]?.id;
    const thumb = thumbID ? el("img", { alt: "", loading: "lazy", src: `/api/assets/${thumbID}/thumbnail?size=thumbnail` }) : el("span", { className: "thumb-placeholder" });
    const body = el("div", {},
      el("strong", { textContent: link.description || title }),
      link.description ? el("p", { className: "message", textContent: title }) : null,
      el("p", { className: "message", textContent: notes }),
      el("a", { href: url, target: "_blank", rel: "noopener noreferrer", textContent: url }));
    return el("div", { className: `shared-link${expired ? " expired" : ""}` }, thumb, body, el("div", { className: "actions" }, copy, remove));
  }));
  $("shared-list").replaceChildren(...rows);
}

const mapLibre = {
  js: "https://unpkg.com/maplibre-gl@5.24.1/dist/maplibre-gl.js",
  jsIntegrity: "sha384-nXMl9YiLoSG5KBPTFgvxVuIqQQcqIvo0bFrvoEaGJC6r7IibIzF1S36Zbf/sKBtL",
  css: "https://unpkg.com/maplibre-gl@5.24.1/dist/maplibre-gl.css",
  cssIntegrity: "sha384-uTttxo/aOKbdE5RlD/SPzSDoDmNvGlUYPjONi2MN/b7c9HPSvW07OIuyP7uL6jxK",
};
let mapLibrePromise = null;

function loadMapLibre() {
  mapLibrePromise ??= new Promise((resolve, reject) => {
    document.head.append(el("link", { rel: "stylesheet", href: mapLibre.css, integrity: mapLibre.cssIntegrity, crossOrigin: "anonymous" }));
    const script = el("script", { src: mapLibre.js, integrity: mapLibre.jsIntegrity, crossOrigin: "anonymous" });
    script.onload = () => resolve(window.maplibregl);
    script.onerror = () => {
      mapLibrePromise = null;
      reject(new Error("Unable to load the map library."));
    };
    document.head.append(script);
  });
  return mapLibrePromise;
}

let map = null;
let mapMarkers = [];
const mapGridLimit = 500;

function markerCollection(markers) {
  return {
    type: "FeatureCollection",
    features: markers.map((m) => ({ type: "Feature", geometry: { type: "Point", coordinates: [m.lon, m.lat] }, properties: { id: m.id } })),
  };
}

async function showMap(params) {
  const maplibregl = await loadMapLibre();
  mapMarkers = await api("/map/markers");
  $("map-message").textContent = mapMarkers.length ? "" : "No photos have a location yet.";
  const focus = params.has("lat") && params.has("lon") ? [Number(params.get("lon")), Number(params.get("lat"))] : null;

  if (map) {
    map.resize();
    map.getSource("assets")?.setData(markerCollection(mapMarkers));
    if (focus) map.jumpTo({ center: focus, zoom: 14 });
    updateMapAssets();
    return;
  }
  const config = await api("/server/config");
  const dark = matchMedia("(prefers-color-scheme: dark)").matches;
  map = new maplibregl.Map({
    container: "map",
    style: dark ? config.mapDarkStyleUrl : config.mapLightStyleUrl,
    center: focus || [0, 20],
    zoom: focus ? 14 : 1.5,
  });
  map.addControl(new maplibregl.NavigationControl(), "top-right");
  const accent = getComputedStyle(document.documentElement).getPropertyValue("--accent").trim() || "#4250af";
  map.on("load", () => {
    map.addSource("assets", { type: "geojson", data: markerCollection(mapMarkers), cluster: true, clusterRadius: 40, clusterMaxZoom: 16 });
    map.addLayer({
      id: "clusters", type: "circle", source: "assets", filter: ["has", "point_count"],
      paint: {
        "circle-color": accent, "circle-opacity": 0.85, "circle-stroke-width": 2, "circle-stroke-color": "#fff",
        "circle-radius": ["step", ["get", "point_count"], 14, 10, 18, 100, 24, 1000, 30],
      },
    });
    map.addLayer({
      id: "cluster-count", type: "symbol", source: "assets", filter: ["has", "point_count"],
      layout: { "text-field": ["get", "point_count_abbreviated"], "text-font": ["Noto Sans Medium"], "text-size": 12 },
      paint: { "text-color": "#fff" },
    });
    map.addLayer({
      id: "points", type: "circle", source: "assets", filter: ["!", ["has", "point_count"]],
      paint: { "circle-color": accent, "circle-radius": 7, "circle-stroke-width": 2, "circle-stroke-color": "#fff" },
    });
    if (!focus && mapMarkers.length) {
      const bounds = new maplibregl.LngLatBounds();
      mapMarkers.forEach((m) => bounds.extend([m.lon, m.lat]));
      map.fitBounds(bounds, { padding: 60, maxZoom: 14, duration: 0 });
    }
    updateMapAssets();
  });
  map.on("click", "clusters", async (e) => {
    const feature = e.features[0];
    const zoom = await map.getSource("assets").getClusterExpansionZoom(feature.properties.cluster_id);
    map.easeTo({ center: feature.geometry.coordinates, zoom });
  });
  map.on("click", "points", (e) => {
    const id = e.features[0].properties.id;
    openViewer(id, () => mapAssetList(mapVisibleMarkers()));
  });
  for (const layer of ["clusters", "points"]) {
    map.on("mouseenter", layer, () => { map.getCanvas().style.cursor = "pointer"; });
    map.on("mouseleave", layer, () => { map.getCanvas().style.cursor = ""; });
  }
  map.on("moveend", updateMapAssets);
}

function mapVisibleMarkers() {
  if (!map) return [];
  const bounds = map.getBounds();
  return mapMarkers.filter((m) => bounds.contains([m.lon, m.lat]));
}

function mapAssetList(markers) {
  return markers.slice(0, mapGridLimit).map((m) => ({ id: m.id, ratio: 1 }));
}

function updateMapAssets() {
  if (currentView !== "map") return;
  const visible = mapVisibleMarkers();
  const assets = mapAssetList(visible);
  const grid = $("map-assets");
  grid.replaceChildren(...assets.map((a) => makeTile(a, () => assets)));
  layoutGrid(grid);
  if (mapMarkers.length) {
    $("map-message").textContent = visible.length > mapGridLimit
      ? `${visible.length} photos in view; showing the newest ${mapGridLimit}. Zoom in to see more.`
      : `${visible.length} photo${visible.length === 1 ? "" : "s"} in view`;
  }
}

async function showDuplicates() {
  const list = $("duplicates-list");
  const groups = await api("/duplicates");
  $("duplicates-message").textContent = groups.length
    ? `${groups.length} group${groups.length === 1 ? "" : "s"} of similar photos. Choose which to keep; the rest are moved to the trash.`
    : "No duplicates found.";
  list.replaceChildren(...groups.map(duplicateGroup));
}

function duplicateGroup(group) {
  const keep = new Set(group.suggestedKeepAssetIds);
  const assets = group.assets.map(assetFromDTO);
  const cards = group.assets.map((a, i) => {
    const box = el("input", { type: "checkbox", checked: keep.has(a.id), title: "Keep" });
    box.addEventListener("change", () => {
      if (box.checked) keep.add(a.id);
      else keep.delete(a.id);
      card.classList.toggle("discard", !box.checked);
      resolve.disabled = keep.size === 0;
    });
    const exif = a.exifInfo || {};
    const thumb = makeTile(assets[i], () => assets);
    thumb.style.height = "160px";
    thumb.style.width = `${Math.round(160 * assets[i].ratio)}px`;
    const card = el("div", { className: "duplicate" }, thumb,
      el("label", { className: "keep" }, box, " Keep"),
      el("div", { className: "sub", textContent: a.originalFileName }),
      el("div", { className: "sub", textContent: [
        a.width && a.height ? `${a.width} × ${a.height}` : "",
        exif.fileSizeInByte ? formatBytes(exif.fileSizeInByte) : "",
      ].filter(Boolean).join(" · ") }),
      el("div", { className: "sub", textContent: formatLocalDate(a) }));
    card.classList.toggle("discard", !keep.has(a.id));
    return card;
  });

  const resolve = el("button", { type: "button", textContent: "Keep selected" });
  const dismiss = el("button", { type: "button", textContent: "Not duplicates" });
  const section = el("section", { className: "duplicate-group" },
    el("div", { className: "duplicate-assets" }, ...cards),
    el("div", { className: "actions" }, resolve, dismiss));

  resolve.addEventListener("click", async () => {
    const trash = group.assets.map((a) => a.id).filter((id) => !keep.has(id));
    try {
      await postJSON("/duplicates/resolve", { groups: [{ duplicateId: group.duplicateId, keepAssetIds: [...keep], trashAssetIds: trash }] });
      section.remove();
    } catch (err) {
      showError(err);
    }
  });
  dismiss.addEventListener("click", async () => {
    try {
      await deleteJSON(`/duplicates/${group.duplicateId}`, {});
      section.remove();
    } catch (err) {
      showError(err);
    }
  });
  return section;
}

let viewerList = () => [];
let viewerIndex = -1;

async function openViewer(id, list = viewerList) {
  viewerList = list;
  viewerIndex = viewerList().findIndex((a) => a.id === id);
  const asset = viewerList()[viewerIndex] || { id };
  const content = $("viewer-content");
  cancelTagging();
  content.replaceChildren();
  $("viewer").hidden = false;
  $("viewer-info").textContent = "";
  $("viewer-details-list").replaceChildren();

  const details = api(`/assets/${id}`);
  let isImage = asset.isImage;
  if (isImage === undefined) {
    isImage = await details.then((d) => d.type === "IMAGE", () => true);
    if (!viewerShowing(id)) return;
  }
  if (isImage) {
    content.append(el("img", { src: `/api/assets/${id}/thumbnail?size=preview` }));
  } else {
    content.append(el("video", {
      src: `/api/assets/${id}/video/playback`,
      poster: `/api/assets/${id}/thumbnail?size=preview`,
      controls: true,
      autoplay: true,
    }));
  }
  await loadDetails(id, details);
}

function viewerShowing(id) {
  return !$("viewer").hidden && viewerList()[viewerIndex]?.id === id;
}

async function loadDetails(id, details = api(`/assets/${id}`)) {
  const [d, texts, faces, albums, allAlbums] = await Promise.all([
    details,
    features.ocr ? api(`/assets/${id}/ocr`).catch(() => []) : [],
    api(`/faces?id=${id}`).catch(() => []),
    api(`/albums?assetId=${id}`).catch(() => []),
    api("/albums").catch(() => []),
  ]);
  if (!viewerShowing(id)) return;
  const link = el("a", { href: `/api/assets/${id}/original`, target: "_blank", textContent: d.originalFileName });
  $("viewer-info").replaceChildren(`${formatLocalDate(d)} · `, link);
  renderDetails(d, texts, faces, albums, allAlbums);
}

// localDateTime is the wall-clock capture time labelled as UTC; fileCreatedAt is the real instant.
function formatLocalDate(details) {
  return new Date(details.localDateTime).toLocaleString(undefined, { timeZone: "UTC", dateStyle: "medium", timeStyle: "short" });
}

function formatOffset(details) {
  const minutes = Math.round((new Date(details.localDateTime) - new Date(details.fileCreatedAt)) / 60000);
  const sign = minutes < 0 ? "-" : "+";
  const abs = Math.abs(minutes);
  return `UTC${sign}${String(Math.floor(abs / 60)).padStart(2, "0")}:${String(abs % 60).padStart(2, "0")}`;
}

function formatBytes(n) {
  const units = ["B", "KB", "MB", "GB"];
  let i = 0;
  while (n >= 1000 && i < units.length - 1) { n /= 1000; i++; }
  return `${n.toFixed(i ? 1 : 0)} ${units[i]}`;
}

function renderDetails(d, texts, faces, albums, allAlbums) {
  const exif = d.exifInfo || {};
  const rows = [];
  const add = (label, ...parts) => rows.push([label, parts.filter((p) => p !== null && p !== undefined && p !== "")]);

  add("Taken", formatLocalDate(d), sub(formatOffset(d)));
  add("File", d.originalFileName, sub(`${d.originalMimeType} · ${formatBytes(exif.fileSizeInByte || 0)}`));
  if (d.width && d.height) {
    add("Size", `${d.width} × ${d.height}`, sub(`${((d.width * d.height) / 1e6).toFixed(1)} MP`));
  }
  if (d.type === "VIDEO") add("Duration", formatDuration(d.duration));
  const camera = [exif.make, exif.model].filter(Boolean).join(" ");
  add("Camera", camera || "Not recorded");
  if (exif.latitude != null && exif.longitude != null) {
    const lat = exif.latitude.toFixed(5), lon = exif.longitude.toFixed(5);
    const map = el("a", {
      href: `https://www.openstreetmap.org/?mlat=${lat}&mlon=${lon}#map=15/${lat}/${lon}`,
      target: "_blank",
      rel: "noopener noreferrer",
      textContent: "View on OpenStreetMap",
    });
    const place = [exif.city, exif.state, exif.country].filter(Boolean).join(", ");
    const links = el("span", { className: "links" }, map);
    if (features.map) links.prepend(el("a", { href: `#/map?lat=${lat}&lon=${lon}`, textContent: "Show on map" }));
    add("Location", place || `${lat}, ${lon}`, sub(place ? `${lat}, ${lon}` : null), sub(links));
  } else {
    add("Location", "Not recorded");
  }
  if (d.type === "IMAGE" || faces.some((f) => f.person)) add("People", peopleDetails(d, faces));
  add("Albums", albumDetails(d, albums, allAlbums));
  const share = el("button", { type: "button", className: "link", textContent: "Create a link" });
  share.addEventListener("click", () => openShareDialog({ type: "INDIVIDUAL", assetIds: [d.id] }, "Share this photo"));
  add("Share", share);
  if (texts.length) {
    add("Text", el("span", { className: "ocr" }, ...texts.map((t) => el("span", { textContent: t.text }))));
  }
  if (d.duplicateId && features.duplicateDetection) {
    add("Duplicates", el("a", { href: "#/duplicates", textContent: "Has similar photos" }));
  }
  add("Uploaded", new Date(d.createdAt).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" }), sub(d.deviceId));

  $("viewer-details-list").replaceChildren(...rows.flatMap(([label, parts]) => [
    el("dt", { textContent: label }),
    el("dd", {}, ...parts),
  ]));
}

function peopleDetails(d, faces) {
  const items = faces.filter((f) => f.person).map((f) => {
    const name = el("a", { href: `#/people/${f.person.id}`, textContent: f.person.name || "Unnamed" });
    name.addEventListener("mouseenter", () => highlightFace(f));
    name.addEventListener("mouseleave", () => highlightFace(null));
    const item = el("span", { className: "chip" }, name);
    if (f.sourceType === "manual") {
      const remove = el("button", { type: "button", className: "remove", title: "Remove this face", textContent: "×" });
      remove.addEventListener("click", async () => {
        try {
          await deleteJSON(`/faces/${f.id}`, { force: true });
          loadDetails(d.id);
        } catch (err) {
          showError(err);
        }
      });
      item.append(remove);
    }
    return item;
  });
  const container = el("span", { className: "people-links" }, ...items);
  if (d.type === "IMAGE") {
    const tag = el("button", { type: "button", className: "link", textContent: "Tag a face" });
    tag.addEventListener("click", () => startTagging(d));
    container.append(tag);
  }
  return container;
}

function albumDetails(d, albums, allAlbums) {
  const items = albums.map((a) => {
    const remove = el("button", { type: "button", className: "remove", title: "Remove from this album", textContent: "×" });
    remove.addEventListener("click", async () => {
      try {
        await deleteJSON(`/albums/${a.id}/assets`, { ids: [d.id] });
        if (currentView === "album" && currentAlbum?.id === a.id) showAlbum(a.id);
        loadDetails(d.id);
      } catch (err) {
        showError(err);
      }
    });
    return el("span", { className: "chip" }, el("a", { href: `#/albums/${a.id}`, textContent: a.albumName || "Untitled" }), remove);
  });
  const member = new Set(albums.map((a) => a.id));
  const select = el("select", { ariaLabel: "Add to album" },
    el("option", { value: "", textContent: "Add to album…" }),
    ...allAlbums.filter((a) => !member.has(a.id)).map((a) => el("option", { value: a.id, textContent: a.albumName || "Untitled" })),
    el("option", { value: "new", textContent: "New album…" }));
  select.addEventListener("change", async () => {
    try {
      if (select.value === "new") await createAlbum([d.id]);
      else if (select.value) await putJSON(`/albums/${select.value}/assets`, { ids: [d.id] });
      loadDetails(d.id);
    } catch (err) {
      showError(err);
    }
    select.value = "";
  });
  return el("span", { className: "album-links" }, ...items, select);
}

function viewerImage() {
  const img = $("viewer-content").querySelector("img");
  return img && img.naturalWidth ? img : null;
}

// overlayOn covers the displayed image so boxes can be positioned in its coordinates.
function overlayOn(img, className) {
  const overlay = el("div", { className });
  Object.assign(overlay.style, {
    left: `${img.offsetLeft}px`, top: `${img.offsetTop}px`, width: `${img.clientWidth}px`, height: `${img.clientHeight}px`,
  });
  $("viewer-content").append(overlay);
  return overlay;
}

function highlightFace(face) {
  $("viewer-content").querySelector(".face-highlight")?.remove();
  const img = viewerImage();
  if (!face || !img) return;
  const overlay = overlayOn(img, "face-highlight");
  const sx = img.clientWidth / face.imageWidth, sy = img.clientHeight / face.imageHeight;
  const box = el("div", { className: "face-box" });
  Object.assign(box.style, {
    left: `${face.boundingBoxX1 * sx}px`, top: `${face.boundingBoxY1 * sy}px`,
    width: `${(face.boundingBoxX2 - face.boundingBoxX1) * sx}px`, height: `${(face.boundingBoxY2 - face.boundingBoxY1) * sy}px`,
  });
  overlay.append(box);
}

let tagging = null;

function cancelTagging() {
  tagging?.overlay.remove();
  tagging?.form?.remove();
  tagging = null;
  $("viewer").classList.remove("tagging");
}

function startTagging(d) {
  const img = viewerImage();
  if (!img) return;
  cancelTagging();
  highlightFace(null);
  const overlay = overlayOn(img, "tag-overlay");
  const box = el("div", { className: "face-box", hidden: true });
  overlay.append(box);
  overlay.title = "Drag a box around the face";
  $("viewer").classList.add("tagging");
  tagging = { overlay };

  let start = null;
  let rect = null;
  const point = (e) => {
    const r = overlay.getBoundingClientRect();
    return [Math.min(Math.max(e.clientX - r.left, 0), r.width), Math.min(Math.max(e.clientY - r.top, 0), r.height)];
  };
  overlay.addEventListener("pointerdown", (e) => {
    e.preventDefault();
    overlay.setPointerCapture(e.pointerId);
    start = point(e);
    tagging.form?.remove();
  });
  overlay.addEventListener("pointermove", (e) => {
    if (!start) return;
    const [x, y] = point(e);
    rect = { x: Math.min(x, start[0]), y: Math.min(y, start[1]), w: Math.abs(x - start[0]), h: Math.abs(y - start[1]) };
    Object.assign(box.style, { left: `${rect.x}px`, top: `${rect.y}px`, width: `${rect.w}px`, height: `${rect.h}px` });
    box.hidden = false;
  });
  overlay.addEventListener("pointerup", () => {
    start = null;
    if (!rect || rect.w < 8 || rect.h < 8) {
      box.hidden = true;
      return;
    }
    showTagForm(d, img, rect);
  });
  overlay.addEventListener("click", (e) => e.stopPropagation());
}

async function showTagForm(d, img, rect) {
  setDetailsOpen(true);
  const input = el("input", { type: "text", placeholder: "Who is this?", autocomplete: "off" });
  const list = el("datalist", { id: "tag-people" });
  input.setAttribute("list", list.id);
  const cancel = el("button", { type: "button", textContent: "Cancel" });
  const form = el("form", { className: "tag-form" }, input, list, el("button", { type: "submit", textContent: "Save" }), cancel);
  tagging.form = form;
  $("viewer-details").insertBefore(form, $("viewer-details-list"));
  input.focus();
  cancel.addEventListener("click", cancelTagging);
  api("/people?withHidden=true&size=1000").then((res) => {
    list.replaceChildren(...res.people.filter((p) => p.name).map((p) => el("option", { value: p.name })));
  }).catch(() => {});

  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    const name = input.value.trim();
    if (!name) return;
    try {
      const matches = await api(`/search/person?withHidden=true&name=${encodeURIComponent(name)}`);
      const person = matches.find((p) => p.name.toLowerCase() === name.toLowerCase()) || await postJSON("/people", { name });
      const sx = img.naturalWidth / img.clientWidth, sy = img.naturalHeight / img.clientHeight;
      const x = Math.round(rect.x * sx), y = Math.round(rect.y * sy);
      await postJSON("/faces", {
        assetId: d.id,
        personId: person.id,
        imageWidth: img.naturalWidth,
        imageHeight: img.naturalHeight,
        x,
        y,
        width: Math.max(1, Math.min(Math.round(rect.w * sx), img.naturalWidth - x)),
        height: Math.max(1, Math.min(Math.round(rect.h * sy), img.naturalHeight - y)),
      });
      cancelTagging();
      loadDetails(d.id);
    } catch (err) {
      showError(err);
    }
  });
}

function sub(content) {
  if (!content) return null;
  return el("span", { className: "sub" }, content);
}

const detailsKey = "fotomi.detailsOpen";

function setDetailsOpen(open) {
  $("viewer-details").hidden = !open;
  $("viewer").classList.toggle("details-open", open);
  localStorage.setItem(detailsKey, open ? "1" : "");
}

setDetailsOpen(localStorage.getItem(detailsKey) === "1");
$("viewer-toggle-details").addEventListener("click", () => setDetailsOpen($("viewer-details").hidden));

function closeViewer() {
  cancelTagging();
  $("viewer").hidden = true;
  $("viewer-content").replaceChildren();
  viewerIndex = -1;
}

function step(delta) {
  const assets = viewerList();
  const next = viewerIndex + delta;
  if (next >= 0 && next < assets.length) openViewer(assets[next].id, viewerList);
}

$("viewer-close").addEventListener("click", closeViewer);
// Close when clicking the backdrop, but not the media, controls or link.
$("viewer").addEventListener("click", (e) => {
  if (["viewer", "viewer-content", "viewer-info"].includes(e.target.id)) closeViewer();
});
$("viewer-prev").addEventListener("click", () => step(-1));
$("viewer-next").addEventListener("click", () => step(1));
document.addEventListener("keydown", (e) => {
  if ($("viewer").hidden || $("share-dialog").open) return;
  if (e.key === "Escape") {
    if (tagging) cancelTagging();
    else closeViewer();
    return;
  }
  if (e.target.closest("input, select, textarea")) return;
  if (e.key === "ArrowLeft") step(-1);
  if (e.key === "ArrowRight") step(1);
  if (e.key === "i") setDetailsOpen($("viewer-details").hidden);
});

async function uploadFiles(files) {
  const status = $("upload-status");
  let done = 0, duplicates = 0, failed = 0;
  for (const file of files) {
    status.textContent = `Uploading ${done + 1} of ${files.length}…`;
    const modified = new Date(file.lastModified).toISOString();
    const form = new FormData();
    form.append("deviceAssetId", `web-${file.name}-${file.lastModified}`);
    form.append("deviceId", "WEB");
    form.append("fileCreatedAt", modified);
    form.append("fileModifiedAt", modified);
    form.append("filename", file.name);
    form.append("assetData", file);
    try {
      const res = await api("/assets", { method: "POST", body: form });
      if (res.status === "duplicate") duplicates++;
    } catch (err) {
      failed++;
      console.error(`Upload of ${file.name} failed`, err);
    }
    done++;
  }
  status.textContent = `Uploaded ${done - failed - duplicates}` +
    (duplicates ? `, ${duplicates} duplicate` : "") +
    (failed ? `, ${failed} failed` : "");
  if (currentView === "timeline") showTimeline();
  else $("timeline").replaceChildren();
}

$("upload-input").addEventListener("change", (e) => {
  uploadFiles([...e.target.files]);
  e.target.value = "";
});

document.addEventListener("dragover", (e) => e.preventDefault());
document.addEventListener("drop", (e) => {
  e.preventDefault();
  if (!$("toolbar").hidden && e.dataTransfer.files.length) uploadFiles([...e.dataTransfer.files]);
});

start();
