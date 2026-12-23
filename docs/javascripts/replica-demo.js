// The diagram on the home page: a table, its replica, and which checksums
// notice what happens to the replica.  The values are recorded from a real
// server by demo/replica.sh (replica-demo-data.js).
(() => {
  "use strict";

  const root = document.getElementById("replica-demo");
  const data = window.replicaDemo;
  if (!root || !data) return;

  // "row" is the order that a scenario is about.
  const scenarios = [
    {
      name: "start",
      button: "Nothing yet",
      verdict: "Same data, stored in a different order.",
      why: "The replica received its rows in another order and has free space from deleted ones. The logical checksum depends on neither.",
    },
    {
      name: "vacuum",
      button: "VACUUM FULL",
      verdict: "Every row moved. The data is the same.",
      why: "The table was rewritten into one block, so the physical checksum changed. The logical checksum did not.",
    },
    {
      name: "rollback",
      button: "Roll back a DELETE",
      row: 5,
      verdict: "Storage changed, the data did not.",
      why: "The rolled-back DELETE of order 5 left its transaction ID in the row header. Only the physical checksum includes that header.",
    },
    {
      name: "update",
      button: "Change one value",
      row: 4,
      verdict: "One amount differs, and every page is valid.",
      why: "Order 4 is 24.90 instead of 42.90. Page checksums cannot see it, because the page was written correctly.",
    },
    {
      name: "lose",
      button: "Lose a row",
      row: 7,
      verdict: "A row is missing, and every page is valid.",
      why: "Order 7 is not on the replica. Nothing on this server is damaged, so only a comparison with the source can find it.",
    },
    {
      name: "damage",
      button: "Damage a byte on disk",
      verdict: "The page is damaged, so there is no checksum.",
      why: "PostgreSQL refuses to read block 1, and both functions stop with its error instead of returning a value you might trust.",
    },
  ];

  const { source, start } = data;
  const amounts = new Map(source.rows.map(([id, , amount]) => [id, amount]));

  const rowHtml = ([id, customer, amount], scenario, side) => {
    const changed = amount !== amounts.get(id);
    const classes = ["row"];
    if (scenario && id === scenario.row) classes.push(side === "source" ? "pair" : "hit");
    if (changed) classes.push("changed");
    return `<div class="${classes.join(" ")}" data-id="${id}" style="--row:var(--site-row-${id})">
      <span>${id}</span><span>${customer}</span><span>${amount}</span></div>`;
  };

  // The blocks of one table.  A missing row is drawn where it was at the start.
  const tableHtml = (state, scenario, side) => {
    const rows = [...(state.rows || start.rows)];
    const missing = new Set();
    if (side === "replica") {
      for (const row of start.rows) {
        if (!rows.some(([id]) => id === row[0])) {
          rows.push(row);
          missing.add(row[0]);
        }
      }
      rows.sort((a, b) => a[3] - b[3] || a[4] - b[4]);
    }
    const blocks = Math.max(state.pages.length, side === "replica" ? start.pages.length : 0);
    let html = "";
    for (let block = 0; block < blocks; block++) {
      const status = state.pages[block];
      if (!status) {
        html += `<div class="block freed"><p>block ${block}<b>freed</b></p></div>`;
        continue;
      }
      let last = 0;
      html += `<div class="block${status === "ok" ? "" : " damaged"}">
        <p>block ${block}<b>${status === "ok" ? "page OK" : "page damaged"}</b></p>`;
      for (const row of rows.filter((r) => r[3] === block)) {
        if (row[4] > last + 1) html += '<div class="free"></div>';
        last = row[4];
        html += missing.has(row[0])
          ? `<div class="row missing" data-id="${row[0]}">${row[0]} missing</div>`
          : rowHtml(row, scenario, side);
      }
      html += "</div>";
    }
    return html;
  };

  const checkHtml = (kind, title, result, values = []) =>
    `<div class="check ${kind}"><p>${title}<b>${result}</b></p>${values
      .map(([label, value]) => `<div>${label}<span>${value}</span></div>`)
      .join("")}</div>`;

  const checksHtml = (state, first) => {
    const failed = !state.rows;
    const same = state.logical === source.logical;
    const damaged = state.pages.filter((status) => status !== "ok").length;
    return (
      checkHtml(same ? "ok" : "bad", "Logical checksum", failed ? "Error" : same ? "Match" : "Differs", [
        ["source", source.logical],
        ["replica", state.logical],
      ]) +
      checkHtml(
        failed ? "bad" : "",
        "Physical checksum",
        failed ? "Error" : first ? "Recorded" : "Changed",
        first
          ? [["replica", start.physical]]
          : [
              ["before", start.physical],
              ["now", state.physical],
            ]
      ) +
      checkHtml(damaged ? "bad" : "ok", "Page checksums", damaged ? `${damaged} mismatch` : "All valid")
    );
  };

  root.innerHTML = `
    <div class="acts" role="group" aria-label="What happens to the replica">
      <span>On the replica:</span>
      ${scenarios.map((s, i) => `<button type="button" data-scenario="${i}">${s.button}</button>`).join("")}
    </div>
    <div class="demo">
      <div><p class="side">Source <span>orders, ${source.rows.length} rows</span></p><div data-part="source"></div></div>
      <div><p class="side">Replica <span data-part="count"></span></p><div data-part="replica"></div></div>
      <div class="result">
        <p class="verdict" data-part="verdict" aria-live="polite"></p>
        <div data-part="checks"></div>
        <p class="why" data-part="why"></p>
      </div>
    </div>
    <p class="note">Every value was recorded on PostgreSQL ${data.version} with data checksums on. Hatching is free space inside a block.</p>`;

  const part = (name) => root.querySelector(`[data-part="${name}"]`);
  const demo = root.querySelector(".demo");
  const still = window.matchMedia("(prefers-reduced-motion: reduce)");

  const show = (index, animate) => {
    const scenario = scenarios[index];
    const state = data[scenario.name];
    const replica = part("replica");
    const before = new Map(
      [...replica.querySelectorAll(".row")].map((row) => [row.dataset.id, row.getBoundingClientRect().top])
    );

    demo.classList.toggle("focused", Boolean(scenario.row));
    part("source").innerHTML = tableHtml(source, scenario, "source");
    replica.innerHTML = tableHtml(state, scenario, "replica");
    part("count").textContent = state.rows ? `orders, ${state.rows.length} rows` : "block 1 unreadable";
    part("verdict").textContent = scenario.verdict;
    part("why").textContent = scenario.why;
    part("checks").innerHTML = checksHtml(state, index === 0);
    root.querySelectorAll("[data-scenario]").forEach((button, i) => {
      button.setAttribute("aria-pressed", String(i === index));
    });

    if (!animate || still.matches) return;
    for (const row of replica.querySelectorAll(".row")) {
      const shift = before.get(row.dataset.id) - row.getBoundingClientRect().top;
      if (Math.abs(shift) > 1) {
        row.animate([{ transform: `translateY(${shift}px)` }, { transform: "none" }], {
          duration: 480,
          easing: "cubic-bezier(.2, .8, .2, 1)",
        });
      }
    }
  };

  // Pointing at a row outlines the same row on the other side.
  const outline = (id) => {
    for (const row of demo.querySelectorAll(".row:not(.missing)")) {
      row.classList.toggle("twin", row.dataset.id === id);
    }
  };
  demo.addEventListener("pointerover", (event) => outline(event.target.closest(".row")?.dataset.id));
  demo.addEventListener("pointerleave", () => outline());

  root.querySelector(".acts").addEventListener("click", (event) => {
    const button = event.target.closest("[data-scenario]");
    if (button) show(Number(button.dataset.scenario), true);
  });
  show(0, false);
})();
