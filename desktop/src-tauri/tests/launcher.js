// Runs the launcher's own script over a stub page and prints what a person
// would see after a failed Remove, and after a copy that works followed at
// once by one the system refuses. launcher_reports_failures in main.rs runs
// it: node launcher.js <index.html>
const fs = require("fs");
const html = fs.readFileSync(process.argv[2], "utf8");
const script = html.slice(html.lastIndexOf("<script>") + 8, html.lastIndexOf("</script>"));

const byId = {};
const made = [];
function element(id) {
  const classes = new Set();
  return {
    id, textContent: "", value: "", style: {}, listeners: {},
    classList: {
      add: (c) => classes.add(c),
      remove: (c) => classes.delete(c),
      toggle: (c, on) => (on ? classes.add(c) : classes.delete(c)),
      contains: (c) => classes.has(c),
    },
    appendChild() {}, removeChild() {}, select() {}, focus() {}, setAttribute() {},
    addEventListener(name, f) { this.listeners[name] = f; },
  };
}
const get = (id) => (byId[id] ||= element(id));
get("remote-form").classList.add("hidden");

let copyWorks = true;
globalThis.document = {
  getElementById: get,
  createElement: () => { const e = element(""); made.push(e); return e; },
  body: element("body"),
  addEventListener() {},
  execCommand: () => copyWorks,
};
const state = {
  profiles: [{ id: "r1", name: "R", mode: "remote", url: "https://r.example" }],
  active_profile_id: "local",
  app_data_dir: "/data",
};
globalThis.window = {
  setTimeout() {}, // the label's own reset never comes in time
  location: { search: "" },
  __TAURI__: { core: { invoke: async (cmd) => {
    if (cmd === "remove_remote_profile") throw "disk full";
    return state;
  } } },
};
Object.defineProperty(globalThis, "navigator", { value: {}, configurable: true });

const settle = () => new Promise((done) => setTimeout(done, 20));
(async () => {
  (0, eval)(script);
  await settle();
  await made.find((e) => e.textContent === "Remove").listeners.click();
  await settle();
  const list = get("profile-list-error");
  const button = get("btn-copy-data-folder");
  await button.listeners.click();
  await settle();
  const afterCopy = button.textContent;
  copyWorks = false;
  await button.listeners.click();
  await settle();
  console.log(JSON.stringify({
    remove_error: list.classList.contains("hidden") ? "" : list.textContent,
    after_copy: afterCopy,
    after_refusal: button.textContent,
    copy_error: get("data-folder-error").textContent,
  }));
})();
