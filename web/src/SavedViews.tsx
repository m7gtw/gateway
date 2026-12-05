import { useCallback, useEffect, useRef, useState } from "react";
import { Bookmark, Link2, Save, Star, Trash2, Users } from "lucide-react";
import { api, can, type Config } from "./api";
import {
  defaultView,
  viewGroups,
  viewIDFromHash,
  type SavedView,
  type ViewDefinition,
  type ViewPreset,
} from "./queryLanguage.ts";
import "./queryLanguage.css";

// Saved views: a named query of the trace explorer or the
// request log with its columns, sort, lens and time range, kept private,
// for a team or for an organization. A view holds no data: opening one
// runs its query as the reader. The server says what this session may do
// (keep its own, share with which teams or organization) and the menu
// offers only that.

type ViewPage = {
  items: SavedView[];
  truncated: boolean;
  own_count: number;
  own_limit: number;
  access: {
    save: boolean;
    share_all: boolean;
    share_teams: string[];
    share_organization: string;
    organizations: boolean;
  };
};

export function SavedViewsMenu({
  config,
  csrf,
  surface,
  current,
  applyDefault,
  presets = [],
  linkBase,
  onApply,
  onPreset,
}: {
  config: Config;
  csrf: string;
  surface: "traces" | "logs";
  // What the screen shows now: what Save keeps.
  current: ViewDefinition;
  // Open the reader's default view once, when the screen was opened with
  // no question of its own.
  applyDefault?: boolean;
  // Ready-made questions of the screen (errors, slow, costly, ...).
  presets?: ViewPreset[];
  // The screen's address, for a link that opens a view (#/traces).
  linkBase: string;
  onApply: (view: SavedView) => void;
  onPreset?: (preset: ViewPreset) => void;
}) {
  const [open, setOpen] = useState(false);
  const [page, setPage] = useState<ViewPage | null>(null);
  const [search, setSearch] = useState("");
  const [error, setError] = useState("");
  const [name, setName] = useState("");
  const [target, setTarget] = useState("private");
  const [team, setTeam] = useState("");
  const [applied, setApplied] = useState<string>("");
  const [busy, setBusy] = useState(false);
  const [note, setNote] = useState("");
  const defaulted = useRef(false);
  // Read once, on arrival: the screen may rewrite its own address.
  const arrivedWith = useRef(viewIDFromHash(window.location.hash));
  const box = useRef<HTMLDivElement>(null);
  const readable = can(config, "saved_views:read");

  const load = useCallback(async () => {
    try {
      const p = await api<ViewPage>(`/views?surface=${surface}`);
      setPage(p);
      setError("");
      return p;
    } catch (e) {
      setError((e as Error).message);
      return null;
    }
  }, [surface]);

  useEffect(() => {
    if (!readable) return;
    void load().then(async (p) => {
      if (!p || defaulted.current) return;
      defaulted.current = true;
      // A link to a view opens it, for whoever may see it.
      const linked = arrivedWith.current;
      if (linked) {
        try {
          const view =
            p.items.find((v) => v.id === linked) ??
            (await api<SavedView>(`/views/${linked}`));
          setApplied(view.id);
          onApply(view);
        } catch {
          setError("The linked view does not exist or is not shared with you.");
          setOpen(true);
        }
        return;
      }
      if (!applyDefault) return;
      const view = defaultView(p.items);
      if (view) {
        setApplied(view.id);
        onApply(view);
      }
    });
    // The default is applied once, on arrival.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [readable, load]);
  // A view link pasted into the address of a console that is already open
  // changes only the fragment: nothing reloads, so the arrival above never
  // runs and the link would silently do nothing.
  useEffect(() => {
    if (!readable) return;
    const arrive = (e: HashChangeEvent) => {
      // The address the change arrived with, not the current one: the
      // screen has already rewritten its own by the time this runs.
      const at = e.newURL.indexOf("#");
      const hash = at < 0 ? "" : e.newURL.slice(at);
      // Only this screen's own address: the listener of the screen being
      // left also hears the change that leaves it.
      if (!hash.startsWith(`${linkBase}?`)) return;
      const linked = viewIDFromHash(hash);
      if (!linked) return;
      void api<SavedView>(`/views/${linked}`)
        .then((view) => {
          setApplied(view.id);
          setError("");
          onApply(view);
        })
        .catch(() => {
          setError("The linked view does not exist or is not shared with you.");
          setOpen(true);
        });
    };
    window.addEventListener("hashchange", arrive);
    return () => window.removeEventListener("hashchange", arrive);
    // onApply is the screen's own setter; the listener reads the address.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [readable, linkBase]);
  useEffect(() => {
    if (!open) return;
    const close = (e: MouseEvent) => {
      if (box.current && !box.current.contains(e.target as Node))
        setOpen(false);
    };
    const key = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    document.addEventListener("mousedown", close);
    document.addEventListener("keydown", key);
    return () => {
      document.removeEventListener("mousedown", close);
      document.removeEventListener("keydown", key);
    };
  }, [open]);
  if (!readable) return null;

  const access = page?.access;
  const teams = access?.share_teams ?? [];
  const shareTeam = !!access && (access.share_all || teams.length > 0);
  const shareOrganization =
    !!access &&
    access.organizations &&
    (access.share_all || !!access.share_organization);
  const act = async (work: () => Promise<unknown>) => {
    setBusy(true);
    setError("");
    try {
      await work();
      await load();
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  const body = (view: {
    name: string;
    description?: string;
    visibility: string;
    team?: string;
    organization?: string;
    shared_default?: boolean;
  }) => ({
    name: view.name,
    description: view.description ?? "",
    visibility: view.visibility,
    ...(view.visibility === "team" ? { team: view.team } : {}),
    ...(view.visibility === "organization"
      ? { organization: view.organization }
      : {}),
    ...(view.shared_default ? { shared_default: true } : {}),
    definition: current,
  });
  const save = () =>
    act(async () => {
      const created = await api<SavedView>(
        "/views",
        {
          method: "POST",
          body: JSON.stringify(
            body({
              name: name.trim(),
              visibility: target,
              team: target === "team" ? team || teams[0] : undefined,
              organization:
                target === "organization"
                  ? access?.share_organization || team
                  : undefined,
            }),
          ),
        },
        csrf,
      );
      setName("");
      setApplied(created.id);
    });
  const appliedView = page?.items.find((v) => v.id === applied);
  const groups = viewGroups(page?.items ?? [], search);

  return (
    <div className="views-menu" ref={box}>
      <button
        type="button"
        className="identity-button views-button"
        aria-haspopup="dialog"
        aria-expanded={open}
        onClick={() => {
          setOpen((v) => !v);
          if (!open) void load();
        }}
      >
        <Bookmark size={14} />
        <span>{appliedView ? appliedView.name : "Views"}</span>
      </button>
      {open && (
        <div className="views-panel" role="dialog" aria-label="Saved views">
          <h3>Saved views</h3>
          <input
            type="search"
            aria-label="Search views"
            placeholder="Search by name or query"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
          />
          {presets.length > 0 && !search.trim() && (
            <section aria-label="Built-in views">
              <h4>Built-in</h4>
              <ul className="views-presets">
                {presets.map((p) => (
                  <li key={p.name}>
                    <button
                      type="button"
                      className="trace-chip trace-chip-link"
                      title={`${p.hint}: ${p.query}`}
                      onClick={() => {
                        setApplied("");
                        setOpen(false);
                        onPreset?.(p);
                      }}
                    >
                      {p.name}
                    </button>
                  </li>
                ))}
              </ul>
            </section>
          )}
          {groups.length === 0 && (
            <p className="views-note">
              {page?.items.length
                ? "No view matches the search."
                : "No saved view yet. A view keeps the query, the time range, the columns and the lens of this screen."}
            </p>
          )}
          {groups.map((g) => (
            <section key={g.title} aria-label={`${g.title} views`}>
              <h4>{g.title}</h4>
              <ul className="views-list">
                {g.views.map((v) => (
                  <li key={v.id}>
                    <button
                      type="button"
                      className="views-apply"
                      title={v.definition.query || "No query"}
                      onClick={() => {
                        setApplied(v.id);
                        setOpen(false);
                        onApply(v);
                      }}
                    >
                      <strong>
                        {v.name}
                        {v.default
                          ? " (default)"
                          : v.shared_default
                            ? ` (${v.visibility} default)`
                            : ""}
                      </strong>
                      <code>
                        {v.definition.scope}
                        {v.visibility === "team" ? ` · team ${v.team}` : ""}
                        {v.visibility === "organization"
                          ? ` · organization ${v.organization}`
                          : ""}
                        {v.definition.query ? ` · ${v.definition.query}` : ""}
                      </code>
                    </button>
                    <span className="views-actions">
                      {access?.save && (
                        <button
                          type="button"
                          className="icon-button"
                          aria-pressed={v.default}
                          aria-label={
                            v.default
                              ? `${v.name} is your default; clear it`
                              : `Make ${v.name} your default`
                          }
                          title={
                            v.default ? "Your default view" : "Make default"
                          }
                          disabled={busy}
                          onClick={() =>
                            act(() =>
                              api(
                                "/views/default",
                                {
                                  method: "PUT",
                                  body: JSON.stringify({
                                    surface,
                                    id: v.default ? null : v.id,
                                  }),
                                },
                                csrf,
                              ),
                            )
                          }
                        >
                          <Star size={14} />
                        </button>
                      )}
                      <button
                        type="button"
                        className="icon-button"
                        aria-label={`Copy a link to ${v.name}`}
                        title="Copy a link that opens this view"
                        onClick={() => {
                          const link = `${window.location.origin}${window.location.pathname}${linkBase}?view=${v.id}`;
                          void navigator.clipboard
                            ?.writeText(link)
                            .then(() => setNote(`Link to "${v.name}" copied.`))
                            .catch(() => setNote(link));
                        }}
                      >
                        <Link2 size={14} />
                      </button>
                      {v.can_edit && v.visibility !== "private" && (
                        <button
                          type="button"
                          className="icon-button"
                          aria-pressed={!!v.shared_default}
                          aria-label={
                            v.shared_default
                              ? `${v.name} is the ${v.visibility} default; clear it`
                              : `Make ${v.name} the ${v.visibility} default`
                          }
                          title={
                            v.shared_default
                              ? `The ${v.visibility}'s default view`
                              : `Make it the ${v.visibility}'s default view`
                          }
                          disabled={busy}
                          onClick={() =>
                            act(() =>
                              api(
                                `/views/${v.id}`,
                                {
                                  method: "PUT",
                                  body: JSON.stringify({
                                    name: v.name,
                                    description: v.description,
                                    visibility: v.visibility,
                                    ...(v.team ? { team: v.team } : {}),
                                    ...(v.visibility === "organization"
                                      ? { organization: v.organization }
                                      : {}),
                                    shared_default: !v.shared_default,
                                    definition: v.definition,
                                    version: v.version,
                                  }),
                                },
                                csrf,
                              ),
                            )
                          }
                        >
                          <Users size={14} />
                        </button>
                      )}
                      {v.can_edit && (
                        <button
                          type="button"
                          className="icon-button"
                          aria-label={`Update ${v.name} with this screen`}
                          title="Update with what this screen shows"
                          disabled={busy}
                          onClick={() =>
                            act(() =>
                              api(
                                `/views/${v.id}`,
                                {
                                  method: "PUT",
                                  body: JSON.stringify({
                                    ...body(v),
                                    version: v.version,
                                  }),
                                },
                                csrf,
                              ),
                            )
                          }
                        >
                          <Save size={14} />
                        </button>
                      )}
                      {v.can_delete && (
                        <button
                          type="button"
                          className="icon-button"
                          aria-label={`Delete ${v.name}`}
                          title="Delete"
                          disabled={busy}
                          onClick={() => {
                            if (
                              !window.confirm(
                                v.visibility === "private"
                                  ? `Delete the view "${v.name}"?`
                                  : `Delete the view "${v.name}" for everyone it is shared with?`,
                              )
                            )
                              return;
                            void act(() =>
                              api(
                                `/views/${v.id}?version=${v.version}`,
                                { method: "DELETE" },
                                csrf,
                              ),
                            );
                          }}
                        >
                          <Trash2 size={14} />
                        </button>
                      )}
                    </span>
                  </li>
                ))}
              </ul>
            </section>
          ))}
          {page?.truncated && (
            <p className="views-note">
              More views exist than one list shows; search to narrow it.
            </p>
          )}
          {access?.save ? (
            <form
              className="views-save"
              aria-label="Save this screen as a view"
              onSubmit={(e) => {
                e.preventDefault();
                if (name.trim()) void save();
              }}
            >
              <input
                type="text"
                aria-label="View name"
                placeholder="Name of the new view"
                maxLength={120}
                value={name}
                onChange={(e) => setName(e.target.value)}
              />
              <div className="views-save-row">
                <select
                  aria-label="Who sees the view"
                  value={target}
                  onChange={(e) => setTarget(e.target.value)}
                >
                  <option value="private">Only me</option>
                  {shareTeam && <option value="team">A team</option>}
                  {shareOrganization && (
                    <option value="organization">My organization</option>
                  )}
                </select>
                {target === "team" &&
                  (teams.length > 0 ? (
                    <select
                      aria-label="Team"
                      value={team || teams[0]}
                      onChange={(e) => setTeam(e.target.value)}
                    >
                      {teams.map((t) => (
                        <option key={t} value={t}>
                          {t}
                        </option>
                      ))}
                    </select>
                  ) : (
                    <input
                      type="text"
                      aria-label="Team"
                      placeholder="Team ID"
                      value={team}
                      onChange={(e) => setTeam(e.target.value)}
                    />
                  ))}
                {target === "organization" && !access.share_organization && (
                  <input
                    type="text"
                    aria-label="Organization"
                    placeholder="Organization ID"
                    value={team}
                    onChange={(e) => setTeam(e.target.value)}
                  />
                )}
                <button
                  type="submit"
                  className="identity-button primary"
                  disabled={busy || !name.trim()}
                >
                  Save view
                </button>
              </div>
              <p className="views-note">
                {page?.own_count ?? 0} of {page?.own_limit ?? 0} views. A view
                keeps no data: whoever opens it sees what their own permissions
                show.
              </p>
            </form>
          ) : (
            <p className="views-note">
              This session reads shared views; keeping its own takes
              saved_views:save in a named session.
            </p>
          )}
          {note && (
            <p className="views-note" role="status">
              {note}
            </p>
          )}
          {error && (
            <p className="views-error" role="alert">
              {error}
            </p>
          )}
        </div>
      )}
    </div>
  );
}
