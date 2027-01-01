const { connect, STATUS_OK } = require("../../sdk/js/norestart.js");

connect({
  app: "js-app",
  onChange: (event) => {
    console.log(`[js-app] hot reload id=${event.id} paths=`, event.paths);
    return STATUS_OK;
  },
  onError: (err) => {
    console.error("[js-app] error:", err.message || err);
  },
});

console.log("js-app listening for norestart events (Ctrl+C to stop)");
