import { Help } from "./Help";
import { useEffect, useRef, useState } from "react";
import { Palette, RotateCcw, Save } from "lucide-react";
import { BotMark } from "./BotMark";
import { api, can, type Config } from "./api";
import {
  accentContrast,
  brandingPayload,
  logoMaxBytes,
  pngHeaderOK,
  type Branding,
} from "./branding";

type BrandingState = {
  version: number;
  branding: Branding;
  source: "default" | "yaml" | "console";
  declared?: boolean;
};

export function BrandMark({
  branding,
  size = 21,
  large = false,
}: {
  branding?: Branding | null;
  size?: number;
  large?: boolean;
}) {
  return (
    <div
      className={
        "brand-icon" +
        (large ? " large" : "") +
        (branding?.logo_data_uri ? "" : " bot")
      }
    >
      {branding?.logo_data_uri ? (
        <img className="brand-logo" src={branding.logo_data_uri} alt="" />
      ) : (
        <BotMark size={Math.round(size * 1.6)} decorative />
      )}
    </div>
  );
}

export function BrandingEditor({
  config,
  csrf,
  onSaved,
}: {
  config: Config | null;
  csrf: string;
  onSaved: (b: Branding | null) => void;
}) {
  const enabled =
    !!config?.features.console_branding &&
    !!config?.features.branding_management &&
    can(config, "branding:manage");
  const [state, setState] = useState<BrandingState | null>(null);
  const [draft, setDraft] = useState<Branding>({ product_name: "" });
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const request = useRef(0);
  useEffect(() => {
    const id = ++request.current;
    if (!enabled) {
      setState(null);
      return;
    }
    api<BrandingState>("/branding")
      .then((next) => {
        if (id !== request.current) return;
        setState(next);
        setDraft({ ...next.branding });
      })
      .catch((e) => id === request.current && setMessage(e.message));
  }, [enabled, config?.version]);
  if (!enabled) return null;
  const contrast = draft.accent_color ? accentContrast(draft.accent_color) : 0;
  const contrastOK = !draft.accent_color || contrast >= 4.5;
  async function readLogo(file?: File) {
    setMessage("");
    if (!file) return;
    const bytes = new Uint8Array(await file.arrayBuffer());
    if (bytes.length > logoMaxBytes || !pngHeaderOK(bytes)) {
      setMessage("Logo must be a PNG up to 48 KiB and 256×256 pixels.");
      return;
    }
    let binary = "";
    bytes.forEach((b) => (binary += String.fromCharCode(b)));
    setDraft((d) => ({
      ...d,
      logo_data_uri: "data:image/png;base64," + btoa(binary),
    }));
  }
  async function save(revert = false) {
    if (!state) return;
    setBusy(true);
    setMessage("");
    try {
      const next = await api<BrandingState>(
        "/branding",
        {
          method: revert ? "DELETE" : "PUT",
          body: JSON.stringify(
            revert
              ? { version: state.version }
              : brandingPayload(draft, state.version),
          ),
        },
        csrf,
      );
      request.current++;
      setState(next);
      setDraft({ ...next.branding });
      onSaved(next.branding.product_name ? next.branding : null);
      setMessage(
        revert
          ? "Reverted to the declared branding."
          : "Branding saved. Other replicas follow on their next sync.",
      );
    } catch (e) {
      setMessage((e as Error).message);
    } finally {
      setBusy(false);
    }
  }
  return (
    <section
      className="panel settings-panel branding-editor"
      aria-label="Console branding"
    >
      <div className="panel-head">
        <div className="panel-title">
          <span className="panel-icon">
            <Palette size={18} />
          </span>
          <h3 aria-label="Console branding">
            Console branding
            <Help>
              Presentation only: name, accent, logo and support link shown in
              the console and login screen. It never changes access or routing.
              Logos are PNG only (no SVG), up to 48 KiB and 256×256.
            </Help>
          </h3>
        </div>
        <span className="badge">
          {state?.source === "console"
            ? "Console override"
            : state?.source === "yaml"
              ? "YAML base"
              : "Default"}
        </span>
      </div>

      {message && <div className="identity-message">{message}</div>}
      {state && (
        <>
          <div className="identity-grid">
            <label>
              Product name
              <input
                value={draft.product_name}
                placeholder="m7gtw"
                onChange={(e) =>
                  setDraft((d) => ({ ...d, product_name: e.target.value }))
                }
              />
            </label>
            <label>
              Accent color
              <span className="branding-color">
                <input
                  type="color"
                  aria-label="Accent color picker"
                  value={draft.accent_color || "#9ca8ff"}
                  onChange={(e) =>
                    setDraft((d) => ({ ...d, accent_color: e.target.value }))
                  }
                />
                <input
                  value={draft.accent_color || ""}
                  placeholder="#9ca8ff"
                  maxLength={7}
                  aria-label="Accent color hex"
                  onChange={(e) =>
                    setDraft((d) => ({ ...d, accent_color: e.target.value }))
                  }
                />
              </span>
            </label>
            <label>
              Support link
              <input
                type="url"
                value={draft.support_url || ""}
                placeholder="https://help.example.com"
                onChange={(e) =>
                  setDraft((d) => ({ ...d, support_url: e.target.value }))
                }
              />
            </label>
            <label>
              Logo (PNG)
              <input
                type="file"
                accept="image/png"
                onChange={(e) => void readLogo(e.target.files?.[0])}
              />
            </label>
          </div>
          {draft.accent_color && (
            <p
              className={"feature-help" + (contrastOK ? "" : " branding-warn")}
              role="status"
            >
              Contrast with console text {contrast.toFixed(1)}:1
              {contrastOK ? "" : " — needs 4.5:1; choose a lighter color"}
            </p>
          )}
          <div className="branding-preview" aria-label="Branding preview">
            <BrandMark branding={draft} />
            <strong>{draft.product_name || "m7gtw"}</strong>
            {draft.logo_data_uri && (
              <button
                type="button"
                className="identity-link danger"
                onClick={() =>
                  setDraft((d) => ({ ...d, logo_data_uri: undefined }))
                }
              >
                Remove logo
              </button>
            )}
          </div>
          <div className="identity-actions">
            {state.source === "console" && (
              <button
                className="identity-button"
                disabled={busy}
                onClick={() => void save(true)}
              >
                <RotateCcw size={15} /> Revert
              </button>
            )}
            <button
              className="identity-button primary"
              disabled={busy || !draft.product_name.trim() || !contrastOK}
              onClick={() => void save()}
            >
              <Save size={15} /> Save branding
            </button>
          </div>
        </>
      )}
    </section>
  );
}
