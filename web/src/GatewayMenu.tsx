import { useEffect, useRef, useState } from "react";
import {
  BookOpen,
  Check,
  ChevronDown,
  Copy,
  ExternalLink,
  Settings2,
  Terminal,
} from "lucide-react";
import { can, type Config, type Page } from "./api";
import { docsHref } from "./docsSite.ts";

// The old "Default workspace" had a chevron and opened nothing. The gateway
// has a single configuration space, so the menu shows what is actually used
// from here: the address for clients, the configuration version and the API
// references.
export function GatewayMenu({
  config,
  onNavigate,
}: {
  config: Config | null;
  onNavigate: (page: Page) => void;
}) {
  const [open, setOpen] = useState(false);
  const [copied, setCopied] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const baseURL = window.location.origin + "/v1";
  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => {
      if (!root.current?.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => {
      document.removeEventListener("mousedown", onDown);
      document.removeEventListener("keydown", onKey);
    };
  }, [open]);
  function go(page: Page) {
    setOpen(false);
    onNavigate(page);
  }
  async function copy() {
    try {
      await navigator.clipboard.writeText(baseURL);
      setCopied(true);
      setTimeout(() => setCopied(false), 1500);
    } catch {
      // Without clipboard permission the address stays visible.
    }
  }
  return (
    <div className="workspace-picker-wrap" ref={root}>
      <button
        className="workspace-picker"
        aria-haspopup="menu"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
      >
        <div className="workspace-avatar">G</div>
        <div>
          <strong>Gateway</strong>
          <small>
            {!config
              ? "Loading…"
              : config.version
                ? `Configuration v${config.version}`
                : "YAML configuration"}
          </small>
        </div>
        <ChevronDown size={15} />
      </button>
      {open && (
        <div className="workspace-menu" role="menu" aria-label="Gateway">
          <div className="workspace-menu-endpoint">
            <small>Base URL for clients</small>
            <code>{baseURL}</code>
            <button
              className="icon-button"
              aria-label="Copy base URL"
              onClick={() => void copy()}
            >
              {copied ? <Check size={14} /> : <Copy size={14} />}
            </button>
          </div>
          {can(config, "endpoints:read") &&
            config?.features.endpoint_catalog && (
              <button role="menuitem" onClick={() => go("access")}>
                <Terminal size={15} /> API reference
              </button>
            )}
          {config?.features.docs_site !== false && (
            <>
              {docsHref(config?.docs_site_url) && (
                <a
                  role="menuitem"
                  href={docsHref(config?.docs_site_url)}
                  target="_blank"
                  rel="noreferrer"
                >
                  <BookOpen size={15} /> Documentation
                  <ExternalLink size={13} />
                </a>
              )}
              <a
                role="menuitem"
                href="/docs/swagger/"
                target="_blank"
                rel="noreferrer"
              >
                <BookOpen size={15} /> Swagger (OpenAPI)
                <ExternalLink size={13} />
              </a>
            </>
          )}
          {can(config, "features:read") && (
            <button role="menuitem" onClick={() => go("configuration")}>
              <Settings2 size={15} /> Settings & sources
            </button>
          )}
        </div>
      )}
    </div>
  );
}
