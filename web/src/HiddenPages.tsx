import { Fragment, useRef, useState } from "react";
import type { Config } from "./api";
import "./DatabaseSettingsDetails.css";
import "./hiddenPages.css";

export type MenuGate = { id: string; available: boolean }[];

export type HiddenPage = {
  label: string;
  group: string;
  purpose: string;
  structural?: string;
  gates: MenuGate[];
  permissionDenied: boolean;
};

export function HiddenPages({
  config,
  pages,
  settingsAvailable,
  openSettings,
}: {
  config: Config;
  pages: HiddenPage[];
  settingsAvailable: boolean;
  openSettings: () => boolean;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const [open, setOpen] = useState(false);
  const catalog = new Map<string, Config["feature_catalog"][number]>(
    open ? config.feature_catalog?.map((flag) => [flag.id, flag]) : [],
  );
  const enterpriseFlag = (id: string) =>
    catalog.get(id)?.edition === "enterprise";
  const enterprise = (page: HiddenPage) =>
    page.gates.every((gate) => gate.some(({ id }) => enterpriseFlag(id)));
  const needsLicence = config.license?.enterprise_available === false;
  const canEnable = config.can_manage && config.features.feature_management;

  return (
    <>
      <button
        ref={trigger}
        type="button"
        className="nav-item"
        aria-haspopup="dialog"
        onClick={() => {
          dialog.current?.showModal();
          setOpen(true);
        }}
      >
        And more…
      </button>
      <dialog
        ref={dialog}
        className="database-settings-dialog hidden-pages-dialog"
        aria-labelledby="hidden-pages-title"
        onClose={() => {
          setOpen(false);
          trigger.current?.focus();
        }}
      >
        <div className="database-settings-dialog-head">
          <h2 id="hidden-pages-title">And more…</h2>
          <button
            type="button"
            className="secondary"
            onClick={() => dialog.current?.close()}
            autoFocus
          >
            Close
          </button>
        </div>
        {open && pages.some(enterprise) && (
          <p>Enterprise pages need a licence.</p>
        )}
        {open && (
          <div
            className="database-settings-content"
            role="region"
            tabIndex={0}
            aria-label="Hidden pages"
          >
            {pages.map((page, index) => {
              const mainFlag = page.gates[0]?.[0];
              const description =
                mainFlag && catalog.get(mainFlag.id)?.description;
              const purpose =
                page.gates.length === 1
                  ? description?.split(/[.;]|,\s/, 1)[0].trim()
                  : undefined;
              const available = page.gates.some((gate) =>
                gate.every((flag) => flag.available),
              );
              const blocked = available
                ? []
                : page.gates.map((gate) =>
                    gate.filter((flag) => !flag.available),
                  );
              const enterprisePage = enterprise(page);
              return (
                <Fragment key={page.label}>
                  {page.group !== pages[index - 1]?.group && (
                    <h3 className="nav-section">{page.group}</h3>
                  )}
                  <div className="hidden-page-row">
                    <strong>{page.label}</strong>
                    {needsLicence && enterprisePage && (
                      <span className="hidden-page-chip">Enterprise</span>
                    )}
                    <small>
                      {purpose && purpose.length <= 100
                        ? purpose
                        : page.purpose}
                    </small>
                    {page.structural ? (
                      <small>{page.structural}</small>
                    ) : available ? (
                      <small>
                        {page.permissionDenied
                          ? "Your role cannot open this page"
                          : "Unavailable to your account"}
                      </small>
                    ) : (
                      <>
                        {blocked.length > 1 && (
                          <small>One of these options must be available.</small>
                        )}
                        {blocked.map((gate) => (
                          <div
                            className="hidden-page-option"
                            key={gate.map(({ id }) => id).join(" ")}
                          >
                            {gate.map(({ id }) => {
                              const flag = catalog.get(id);
                              const enabled =
                                flag?.enabled ?? config.features[id];
                              return (
                                <small key={id}>
                                  <code className="hidden-page-chip">{id}</code>{" "}
                                  {needsLicence &&
                                    enterpriseFlag(id) &&
                                    !enterprisePage && (
                                      <>
                                        <span className="hidden-page-chip">
                                          Enterprise
                                        </span>{" "}
                                      </>
                                    )}
                                  {enabled === true ? (
                                    "Unavailable to your account"
                                  ) : enabled === undefined ? (
                                    "Flag state unavailable"
                                  ) : flag?.runtime_mutable === false ? (
                                    "Set in YAML, restart"
                                  ) : settingsAvailable &&
                                    flag?.runtime_mutable ? (
                                    <a
                                      href="#/configuration"
                                      onClick={(event) => {
                                        event.preventDefault();
                                        if (openSettings())
                                          dialog.current?.close();
                                      }}
                                    >
                                      {canEnable
                                        ? "Turn on in Settings & sources"
                                        : "View in Settings & sources"}
                                    </a>
                                  ) : (
                                    "Ask an administrator about this flag"
                                  )}
                                </small>
                              );
                            })}
                          </div>
                        ))}
                      </>
                    )}
                  </div>
                </Fragment>
              );
            })}
          </div>
        )}
      </dialog>
    </>
  );
}
