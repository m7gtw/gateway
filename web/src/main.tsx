import { createRoot } from "react-dom/client";
import { setBotFavicon } from "./BotMark";
import App from "./App";
import { initTheme } from "./themeMode";
import "./style.css";
import "./tokens.css";
import "./density.css";
import "./theme.css";

// The theme is applied before the first render, so no screen flashes the
// other one.
initTheme();
// A console page restored from the back/forward cache reloads, as it did
// when the page was no-store: the reload asks the gateway again (304 while
// the build is the same) and the session is checked anew, so a sign-out
// elsewhere never leaves a stale screen on Back.
window.addEventListener("pageshow", (event) => {
  if (event.persisted) location.reload();
});
setBotFavicon();
createRoot(document.getElementById("root")!).render(<App />);
