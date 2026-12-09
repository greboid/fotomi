"use strict";

const key = decodeURIComponent(location.pathname.split("/")[2] || "");
const base = `/share/${encodeURIComponent(key)}`;
const $ = (id) => document.getElementById(id);

let info = null;
let current = -1;

function el(tag, props = {}, ...children) {
  const e = Object.assign(document.createElement(tag), props);
  e.append(...children);
  return e;
}

function assetURL(asset, path) {
  return `${base}/assets/${encodeURIComponent(asset.id)}/${path}`;
}

function formatDuration(ms) {
  const s = Math.round(ms / 1000);
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, "0")}`;
}

async function load() {
  const res = await fetch(`${base}/info`, { credentials: "same-origin" });
  if (res.status === 401) {
    $("password-form").hidden = false;
    $("password").focus();
    return;
  }
  if (!res.ok) {
    $("message").textContent = res.status === 404 ? "This link doesn't exist or has expired." : "Unable to load this link.";
    return;
  }
  info = await res.json();
  render();
}

function render() {
  $("password-form").hidden = true;
  const title = info.title || info.description || "Shared photos";
  document.title = title;
  $("title").textContent = title;
  $("description").textContent = info.title ? info.description : "";
  if (info.expiresAt) {
    $("expiry").textContent = `Available until ${new Date(info.expiresAt).toLocaleString()}`;
  }
  if (info.assets.length === 0) {
    $("message").textContent = "Nothing has been shared here yet.";
  }
  const grid = $("grid");
  grid.replaceChildren();
  info.assets.forEach((asset, i) => {
    const aspect = asset.width && asset.height ? asset.width / asset.height : 1;
    const tile = el("button", { type: "button", className: "tile" },
      el("img", { loading: "lazy", alt: "", src: assetURL(asset, "thumbnail") }));
    tile.style.width = `calc(var(--row-height) * ${aspect})`;
    tile.style.flexGrow = String(aspect);
    if (asset.type === "VIDEO" && asset.duration) {
      tile.append(el("span", { className: "duration", textContent: formatDuration(asset.duration) }));
    }
    tile.addEventListener("click", () => open(i));
    grid.append(tile);
  });
}

function describe(asset) {
  const m = asset.metadata;
  if (!m) return "";
  const parts = [m.fileName];
  if (m.takenAt) parts.push(new Date(m.takenAt).toLocaleString());
  const place = [m.city, m.country].filter(Boolean).join(", ");
  if (place) parts.push(place);
  const camera = [m.make, m.model].filter(Boolean).join(" ");
  if (camera) parts.push(camera);
  return parts.join(" · ");
}

function open(i) {
  current = i;
  const asset = info.assets[i];
  const content = $("viewer-content");
  if (asset.type === "VIDEO") {
    content.replaceChildren(el("video", {
      src: assetURL(asset, "video"),
      poster: assetURL(asset, "thumbnail?size=preview"),
      controls: true,
      autoplay: true,
    }));
  } else {
    content.replaceChildren(el("img", { alt: "", src: assetURL(asset, "thumbnail?size=preview") }));
  }
  $("viewer-info").textContent = describe(asset);
  const download = $("viewer-download");
  download.hidden = !asset.download;
  download.href = assetURL(asset, "download");
  $("viewer-prev").hidden = i === 0;
  $("viewer-next").hidden = i === info.assets.length - 1;
  $("viewer").hidden = false;
}

function close() {
  current = -1;
  $("viewer").hidden = true;
  $("viewer-content").replaceChildren();
}

function step(delta) {
  const next = current + delta;
  if (current >= 0 && next >= 0 && next < info.assets.length) open(next);
}

$("viewer-close").addEventListener("click", close);
$("viewer-prev").addEventListener("click", () => step(-1));
$("viewer-next").addEventListener("click", () => step(1));
$("viewer").addEventListener("click", (e) => {
  if (e.target === $("viewer") || e.target === $("viewer-content")) close();
});
document.addEventListener("keydown", (e) => {
  if (current < 0) return;
  if (e.key === "Escape") close();
  if (e.key === "ArrowLeft") step(-1);
  if (e.key === "ArrowRight") step(1);
});

$("password-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  $("password-error").textContent = "";
  const res = await fetch(`${base}/login`, {
    method: "POST",
    credentials: "same-origin",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ password: $("password").value }),
  });
  if (!res.ok) {
    $("password-error").textContent = res.status === 401 ? "Incorrect password." : "Unable to check the password.";
    return;
  }
  load();
});

load();
