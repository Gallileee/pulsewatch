// Live updates: the server sends an event after every check; the page then fetches the
// rendered live part again (at most once a second) and swaps it in. A static page (pulsewatch
// -once -site, e.g. on GitHub Pages) has no server: it fetches itself again every minute.
// Without JavaScript the page still works, it just doesn't update itself.
(() => {
  "use strict";

  const live = document.getElementById("live");
  const state = document.getElementById("live-state");
  const MIN_GAP = 1000;
  const STATIC = document.body.dataset.mode === "static";
  let last = 0;
  let timer = null;
  let loading = false;

  function setState(on, text) {
    state.textContent = text;
    state.classList.toggle("on", on);
  }

  async function refresh() {
    timer = null;
    if (loading) {
      schedule();
      return;
    }
    loading = true;
    last = Date.now();
    try {
      // Ask only for the cards that changed since the version shown now.
      const since = live.querySelector("[data-version]")?.dataset.version ?? "";
      const url = STATIC ? location.pathname : `partials/live?since=${encodeURIComponent(since)}`;
      const response = await fetch(url, { cache: "no-store" });
      if (response.ok) {
        const html = await response.text();
        if (STATIC) {
          const fresh = new DOMParser().parseFromString(html, "text/html").getElementById("live");
          if (fresh) live.innerHTML = fresh.innerHTML;
        } else {
          show(html);
        }
        relativeTimes();
      }
    } catch {
      // The stream reconnects by itself; the next event tries again.
    } finally {
      loading = false;
    }
  }

  // Swaps in the live part. In place of a card that hasn't changed there may be a mark (data-same):
  // that card stays as it is, and so does the list, so the browser lays out only what is new.
  function show(html) {
    const parsed = document.createElement("template");
    parsed.innerHTML = html;
    const fresh = parsed.content;
    if (!fresh.querySelector("[data-same]")) {
      live.replaceChildren(fresh);
      return;
    }
    const isCards = (el) => el.classList.contains("targets");
    const cards = [...live.children].find(isCards);
    for (const el of [...live.children]) if (el !== cards) el.remove();
    let before = true;
    for (const el of [...fresh.children]) {
      if (isCards(el)) {
        before = false;
        for (const card of el.querySelectorAll(".target")) document.getElementById(card.id).replaceWith(card);
      } else if (before) {
        cards.before(el);
      } else {
        live.append(el);
      }
    }
  }

  function schedule() {
    if (timer !== null) return;
    timer = setTimeout(refresh, Math.max(0, MIN_GAP - (Date.now() - last)));
  }

  function relative(date) {
    const seconds = Math.round((Date.now() - date.getTime()) / 1000);
    if (seconds < 5) return "just now";
    if (seconds < 60) return `${seconds} s ago`;
    const minutes = Math.round(seconds / 60);
    if (minutes < 60) return `${minutes} min ago`;
    const hours = Math.round(minutes / 60);
    if (hours < 48) return `${hours} h ago`;
    return `${Math.round(hours / 24)} days ago`;
  }

  function relativeTimes() {
    for (const el of document.querySelectorAll("time[data-relative]")) {
      const date = new Date(el.getAttribute("datetime"));
      if (Number.isNaN(date.getTime())) continue;
      if (!el.title) el.title = el.textContent.trim();
      el.textContent = relative(date);
    }
  }

  relativeTimes();
  setInterval(relativeTimes, 5000);

  if (STATIC) {
    setInterval(refresh, 60000);
    return;
  }
  if (!("EventSource" in window)) return;
  const events = new EventSource("api/events");
  events.addEventListener("open", () => setState(true, "Live"));
  events.addEventListener("error", () => setState(false, "Reconnecting…"));
  events.addEventListener("check", schedule);
})();
