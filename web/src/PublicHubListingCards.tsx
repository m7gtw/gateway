import { Bot, Plug, Sparkles } from "lucide-react";
import type {
  HubListingKind,
  PublicHubAgent,
  PublicHubItem,
  PublicHubMCPServer,
  PublicHubSkill,
} from "./publicHubListings";

const icons = { mcp_servers: Plug, agents: Bot, skills: Sparkles };

// Shared by the public page and the console preview, so the console shows
// exactly what anonymous visitors see (no iframe, no second rendering).
export function PublicHubListingCards({
  kind,
  items,
}: {
  kind: HubListingKind;
  items: PublicHubItem[];
}) {
  const Icon = icons[kind];
  return (
    <div className="public-hub-grid">
      {items.map((item) => (
        <article className="public-hub-card" key={item.id}>
          <div className="public-hub-card-heading">
            <span className="public-hub-model-icon">
              <Icon size={21} />
            </span>
            <span className="public-hub-published">Published</span>
          </div>
          <h2>{item.title}</h2>
          <code className="public-hub-model-id">{item.id}</code>
          {item.description && <p>{item.description}</p>}
          <HubItemFacts kind={kind} item={item} />
          {!!item.tags.length && (
            <div className="public-hub-tags" aria-label="Published tags">
              {item.tags.map((tag) => (
                <span key={tag}>{tag}</span>
              ))}
            </div>
          )}
        </article>
      ))}
    </div>
  );
}

function HubItemFacts({
  kind,
  item,
}: {
  kind: HubListingKind;
  item: PublicHubItem;
}) {
  if (kind === "mcp_servers") {
    const server = item as PublicHubMCPServer;
    return (
      <>
        <dl className="public-hub-usage">
          <dt>Transport</dt>
          <dd>{server.transport.replaceAll("_", " ")}</dd>
          <dt>List tools</dt>
          <dd>
            <code>GET {server.tools_path}</code>
          </dd>
          <dt>Call a tool</dt>
          <dd>
            <code>POST {server.call_path}</code>
          </dd>
        </dl>
      </>
    );
  }
  if (kind === "agents") {
    const agent = item as PublicHubAgent;
    return (
      <dl className="public-hub-usage">
        <dt>Agent card</dt>
        <dd>
          <code>GET {agent.card_path}</code>
        </dd>
        <dt>Send a message</dt>
        <dd>
          <code>POST {agent.endpoint}</code>
        </dd>
      </dl>
    );
  }
  const skill = item as PublicHubSkill;
  return (
    <>
      <div className="public-hub-capabilities" aria-label="Files">
        {skill.files.map((file) => (
          <span key={file}>{file}</span>
        ))}
      </div>
      <dl className="public-hub-usage">
        <dt>Revision</dt>
        <dd>{skill.revision}</dd>
        <dt>Files SHA-256</dt>
        <dd>
          <code>{skill.files_sha256.slice(0, 16)}…</code>
        </dd>
        <dt>Bundle</dt>
        <dd>
          <code>GET {skill.bundle_path}</code>
        </dd>
      </dl>
    </>
  );
}
