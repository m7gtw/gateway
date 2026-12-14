import { TriangleAlert } from "lucide-react";
import type { Config } from "./api";
import { docsHref } from "./docsSite.ts";
import { featureAvailable } from "./featureAccess";

// The session the shared admin token opened (bootstrap_admin) is the only
// global administrator without a user ID. The server revokes such sessions
// once admin.token_login is false, so the warning lasts exactly as long as
// the shared token can still sign in, and needs no field of its own.
function sharedAdminSession(config: Config | null): boolean {
  return config?.admin_role === "admin" && !config.admin_user_id;
}

export function SharedTokenBanner({ config }: { config: Config | null }) {
  if (!sharedAdminSession(config)) return null;
  const docs = docsHref(
    config?.docs_site_url,
    "features/console/#turn-off-the-shared-token-sign-in",
  );
  return (
    <div className="warning-banner" role="status" data-shared-token-banner="">
      <TriangleAlert size={18} aria-hidden="true" />
      <p>
        <strong>You are signed in with the shared admin token.</strong> Anyone
        who holds it is an administrator, and the audit cannot tell people
        apart. Create a named administrator in{" "}
        {featureAvailable(config, "console_users") ? (
          <a href="#/users">Console users</a>
        ) : (
          <>
            Console users (turn on <code>console_users</code>)
          </>
        )}
        , sign in as that person, then turn shared-token sign-in off with{" "}
        <code>admin.token_login: false</code>.{" "}
        {docs && (
          <a href={docs} target="_blank" rel="noreferrer">
            How to turn it off
          </a>
        )}
      </p>
    </div>
  );
}
