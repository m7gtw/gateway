import { Modal } from "./Modal";
import { useEffect, useState, type FormEvent } from "react";
import { Plus } from "lucide-react";
import { api, time } from "./api";
import { Help, More } from "./Help";
import { ListToolbar } from "./ListToolbar";
import { prefsKey, readPrefs, writePrefs } from "./listPrefs";
import { PageTitle } from "./PageTitle";
import { RowMenu } from "./RowMenu";
import "./eventWebhooks.css";

type Endpoint = {
  id: string;
  version: number;
  url_origin: string;
  events: string[];
  enabled: boolean;
  source: "yaml" | "console";
};

type EndpointList = {
  items: Endpoint[];
  events: string[];
  max_endpoints: number;
};
type SavedEndpoint = { endpoint: Endpoint; signing_secret?: string };
type Delivery = {
  endpoint_id: string;
  event_id: string;
  event: string;
  status: "pending" | "delivered" | "failed";
  attempts: number;
  last_http_status?: number;
  last_error_class?: string;
  created_at: string;
};
type DeliveryPage = {
  items: Delivery[];
  has_more: boolean;
  next_offset: number;
};

const initialFilters = { endpoint: "", event: "", status: "" };
const deliveryPageSize = 50;

const endpointColumns = ["Events", "State", "Source"];
const deliveryColumns = ["State", "Attempts", "HTTP status", "Queued"];

function useWebhookColumns(viewer: string, table: string) {
  const key = prefsKey(viewer, table);
  const [hidden, setHidden] = useState(() => readPrefs(key).hidden ?? []);
  return {
    visible: (name: string) => !hidden.includes(name),
    toggle(name: string) {
      const next = hidden.includes(name)
        ? hidden.filter((column) => column !== name)
        : [...hidden, name];
      writePrefs(key, { hidden: next });
      setHidden(next);
    },
  };
}

function WebhookColumns({
  table,
  columns,
  control,
}: {
  table: string;
  columns: string[];
  control: ReturnType<typeof useWebhookColumns>;
}) {
  return (
    <RowMenu label={`${table} columns`} buttonText="Columns">
      {columns.map((column) => (
        <button
          key={column}
          type="button"
          aria-pressed={control.visible(column)}
          onClick={() => control.toggle(column)}
        >
          {column}
          {control.visible(column) ? " ✓" : ""}
        </button>
      ))}
    </RowMenu>
  );
}

function deliveryKey(delivery: Delivery) {
  return `${delivery.endpoint_id}:${delivery.event_id}`;
}

function toggleSelection(values: string[], id: string) {
  return values.includes(id)
    ? values.filter((value) => value !== id)
    : [...values, id];
}

function endpointURL(id: string) {
  return "/event-webhooks/" + encodeURIComponent(id);
}

function errorText(error: unknown) {
  return error instanceof Error ? error.message : "Request failed";
}

export function EventWebhooksPage({
  csrf,
  viewer,
}: {
  csrf: string;
  viewer: string;
}) {
  const [inventory, setInventory] = useState<EndpointList>();
  const [deliveries, setDeliveries] = useState<DeliveryPage>();
  const [refresh, setRefresh] = useState(0);
  const [query, setQuery] = useState("");
  const [filters, setFilters] = useState(initialFilters);
  const [offset, setOffset] = useState(0);
  const [busy, setBusy] = useState(false);
  const [draft, setDraft] = useState<
    Pick<Endpoint, "id" | "version" | "events" | "enabled"> & {
      url: string;
      signing_secret_env: string;
    }
  >();
  const [yamlMode, setYamlMode] = useState(false);
  const [yamlPreview, setYamlPreview] = useState("");
  const [secret, setSecret] = useState<{ id: string; value: string }>();
  const [inventoryError, setInventoryError] = useState("");
  const [deliveryError, setDeliveryError] = useState("");
  const [editError, setEditError] = useState("");
  const [rowMessages, setRowMessages] = useState<Record<string, string>>({});
  const [selectedEndpoints, setSelectedEndpoints] = useState<string[]>([]);
  const [selectedDeliveries, setSelectedDeliveries] = useState<string[]>([]);
  const [deliveryDetail, setDeliveryDetail] = useState<Delivery>();
  const [progress, setProgress] = useState("");
  const endpointDisplay = useWebhookColumns(viewer, "webhook-endpoints");
  const deliveryDisplay = useWebhookColumns(viewer, "webhook-deliveries");

  useEffect(() => {
    const load = new AbortController();
    api<EndpointList>("/event-webhooks", { signal: load.signal }).then(
      (result) => {
        if (load.signal.aborted) return;
        setInventory(result);
        setInventoryError("");
      },
      (error) => {
        if (!load.signal.aborted) setInventoryError(errorText(error));
      },
    );
    return () => load.abort();
  }, [refresh]);

  useEffect(() => {
    const load = new AbortController();
    const params = new URLSearchParams({
      ...filters,
      offset: String(offset),
      limit: String(deliveryPageSize),
    });
    api<DeliveryPage>("/event-webhook-deliveries?" + params, {
      signal: load.signal,
    }).then(
      (result) => {
        if (load.signal.aborted) return;
        setDeliveries(result);
        setDeliveryError("");
      },
      (error) => {
        if (!load.signal.aborted) setDeliveryError(errorText(error));
      },
    );
    return () => load.abort();
  }, [filters, offset, refresh]);

  const endpoints = inventory?.items ?? [];
  const visible = endpoints.filter((endpoint) =>
    `${endpoint.id} ${endpoint.url_origin}`
      .toLowerCase()
      .includes(query.trim().toLowerCase()),
  );
  const updateFilter = (key: keyof typeof filters, value: string) => {
    setFilters((previous) => ({ ...previous, [key]: value }));
    setOffset(0);
    setDeliveries(undefined);
  };
  const edit = (endpoint?: Endpoint) => {
    setSecret(undefined);
    setEditError("");
    setYamlMode(false);
    setYamlPreview("");
    setDraft(
      endpoint
        ? {
            id: endpoint.id,
            version: endpoint.version,
            events: endpoint.events,
            enabled: endpoint.enabled,
            url: "",
            signing_secret_env: "",
          }
        : {
            id: "",
            version: 0,
            events: [],
            enabled: true,
            url: "",
            signing_secret_env: "",
          },
    );
  };

  async function send<T>(path: string, method: string, body?: object) {
    return api<T>(
      path,
      { method, body: body ? JSON.stringify(body) : undefined },
      csrf,
    );
  }

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!draft) return;
    const { id, signing_secret_env, ...body } = draft;
    if (yamlMode) {
      setYamlPreview(
        [
          "event_webhooks:",
          "  endpoints:",
          `    - id: ${JSON.stringify(id)}`,
          `      version: ${body.version}`,
          `      url: ${JSON.stringify(body.url)}`,
          `      events: ${JSON.stringify(body.events)}`,
          `      enabled: ${body.enabled}`,
          `      signing_secret_env: ${JSON.stringify(signing_secret_env)}`,
        ].join("\n"),
      );
      return;
    }
    setBusy(true);
    setEditError("");
    try {
      const response = await send<SavedEndpoint>(endpointURL(id), "PUT", body);
      if (response.signing_secret)
        setSecret({ id, value: response.signing_secret });
      setDraft(undefined);
      setRefresh((value) => value + 1);
    } catch (error) {
      setEditError(errorText(error));
    } finally {
      setBusy(false);
    }
  }

  async function runActions(
    actions: { key: string; send: () => Promise<string> }[],
  ) {
    setBusy(true);
    for (const [index, action] of actions.entries()) {
      if (actions.length > 1)
        setProgress(`Processing ${index + 1} of ${actions.length}`);
      setRowMessages((previous) => ({ ...previous, [action.key]: "" }));
      try {
        const message = await action.send();
        setRowMessages((previous) => ({ ...previous, [action.key]: message }));
      } catch (error) {
        setRowMessages((previous) => ({
          ...previous,
          [action.key]: errorText(error),
        }));
      }
    }
    setProgress(actions.length > 1 ? `${actions.length} processed` : "");
    setRefresh((value) => value + 1);
    setBusy(false);
  }

  const runRow = (key: string, send: () => Promise<string>) =>
    runActions([{ key, send }]);

  const canRetry = (delivery: Delivery) =>
    delivery.status === "failed" &&
    delivery.last_error_class !== "destination_changed" &&
    endpoints.some(
      (endpoint) => endpoint.id === delivery.endpoint_id && endpoint.enabled,
    );

  const retry = (delivery: Delivery) => ({
    key: deliveryKey(delivery),
    send: async () => {
      await send(
        endpointURL(delivery.endpoint_id) +
          "/deliveries/" +
          encodeURIComponent(delivery.event_id) +
          "/retry",
        "POST",
      );
      return "Retry queued.";
    },
  });

  function endpointAction(
    endpoint: Endpoint,
    action: "test" | "rotate" | "toggle" | "delete",
  ) {
    if (
      action === "delete" &&
      !window.confirm(`Delete webhook "${endpoint.id}"?`)
    )
      return;
    if (
      action === "rotate" &&
      !window.confirm(
        `Rotate the signing secret for "${endpoint.id}"? New deliveries will use the new secret immediately.`,
      )
    )
      return;
    setSecret(undefined);
    void runRow(endpoint.id, async () => {
      const path = endpointURL(endpoint.id);
      const { version } = endpoint;
      switch (action) {
        case "test":
          await send(path + "/test", "POST");
          return "Test queued. Refresh deliveries to check the result.";
        case "rotate": {
          const response = await send<SavedEndpoint>(path + "/rotate", "POST", {
            version,
          });
          if (response.signing_secret)
            setSecret({ id: endpoint.id, value: response.signing_secret });
          return "Signing secret rotated.";
        }
        case "toggle":
          await send(path, "PUT", {
            version,
            events: endpoint.events,
            enabled: !endpoint.enabled,
          });
          return endpoint.enabled ? "Endpoint disabled." : "Endpoint enabled.";
        case "delete":
          await send(path, "DELETE", { version });
          return "";
      }
    });
  }

  return (
    <div className="page event-webhooks">
      <div className="page-heading compact">
        <PageTitle title="Webhooks">
          Subscribe endpoints to gateway events. Verify the signature against
          the original request body and deduplicate by the Idempotency-Key
          header.
        </PageTitle>
        <button
          className="identity-button primary"
          type="button"
          onClick={() => edit()}
          disabled={
            busy || !inventory || endpoints.length >= inventory.max_endpoints
          }
        >
          <Plus size={16} /> Add endpoint
        </button>
      </div>
      {progress && <span role="status">{progress}</span>}
      {inventoryError && (
        <div className="identity-message" role="alert">
          {inventoryError}
        </div>
      )}
      {secret && (
        <section className="panel identity-form" role="status">
          <div className="panel-head">
            <h2>Signing secret for {secret.id}</h2>
            <button
              className="identity-button"
              type="button"
              onClick={() => setSecret(undefined)}
            >
              Done
            </button>
          </div>
          <label>
            Save this secret before closing.
            <input
              value={secret.value}
              readOnly
              onFocus={(event) => event.target.select()}
              autoComplete="off"
            />
          </label>
        </section>
      )}
      {draft && yamlPreview && (
        <Modal
          title="Webhook YAML"
          onClose={() => {
            setYamlPreview("");
            setDraft(undefined);
          }}
        >
          <div className="identity-form">
            <label>
              Merge this endpoint into the gateway YAML and restart the gateway.
              <textarea
                rows={9}
                readOnly
                value={yamlPreview}
                onFocus={(event) => event.target.select()}
              />
            </label>
            <button
              className="identity-button"
              type="button"
              onClick={() => setYamlPreview("")}
            >
              Back to editor
            </button>
          </div>
        </Modal>
      )}
      {draft && !yamlPreview && (
        <Modal
          title={draft.version ? draft.id : "New endpoint"}
          onClose={() => setDraft(undefined)}
          busy={busy}
        >
          <form className="identity-form" onSubmit={save}>
            <div className="identity-grid">
              {!draft.version && (
                <label>
                  Endpoint ID
                  <input
                    required
                    maxLength={64}
                    pattern="[a-z][a-z0-9_\-]{0,63}"
                    placeholder="operations"
                    value={draft.id}
                    onChange={(event) =>
                      setDraft({ ...draft, id: event.target.value })
                    }
                  />
                </label>
              )}
              <label>
                URL{" "}
                <Help>
                  Use HTTPS. Plain HTTP is available for loopback only if the
                  gateway operator allows it.
                </Help>
                <input
                  type="url"
                  required={!draft.version || yamlMode}
                  maxLength={2048}
                  value={draft.url}
                  placeholder={
                    draft.version && !yamlMode
                      ? "Keep current URL"
                      : "https://receiver.example/events"
                  }
                  onChange={(event) =>
                    setDraft({ ...draft, url: event.target.value })
                  }
                />
              </label>
            </div>
            <fieldset className="webhook-event-picker">
              <legend>Events</legend>
              {inventory?.events.map((event) => (
                <label key={event}>
                  <input
                    type="checkbox"
                    checked={draft.events.includes(event)}
                    onChange={(change) =>
                      setDraft({
                        ...draft,
                        events: change.target.checked
                          ? [...draft.events, event]
                          : draft.events.filter((current) => current !== event),
                      })
                    }
                  />
                  {event}
                </label>
              ))}
            </fieldset>
            <More summary="Endpoint state">
              <label className="webhook-checkbox">
                <input
                  type="checkbox"
                  checked={draft.enabled}
                  onChange={(event) =>
                    setDraft({ ...draft, enabled: event.target.checked })
                  }
                />{" "}
                Enabled
              </label>
            </More>
            <label className="webhook-checkbox">
              <input
                type="checkbox"
                checked={yamlMode}
                disabled={busy}
                onChange={(event) => setYamlMode(event.target.checked)}
              />{" "}
              Prepare YAML declaration
            </label>
            {yamlMode && (
              <label>
                Signing secret environment variable{" "}
                <Help>
                  Enter the name of the variable on the gateway host that holds
                  the 32–256 byte signing secret.
                </Help>
                <input
                  type="text"
                  name="signing_secret_env"
                  required
                  autoComplete="off"
                  spellCheck={false}
                  maxLength={128}
                  pattern="[A-Za-z_][A-Za-z0-9_]{0,127}"
                  value={draft.signing_secret_env}
                  onChange={(event) =>
                    setDraft({
                      ...draft,
                      signing_secret_env: event.target.value,
                    })
                  }
                />
              </label>
            )}
            {editError && (
              <div className="identity-message" role="alert">
                {editError}
              </div>
            )}
            <div className="identity-actions">
              <button
                className="identity-button primary"
                type="submit"
                disabled={busy || draft.events.length === 0}
              >
                {yamlMode ? "Preview YAML" : "Save endpoint"}
              </button>
              <button
                className="identity-button"
                type="button"
                onClick={() => setDraft(undefined)}
                disabled={busy}
              >
                Cancel
              </button>
            </div>
          </form>
        </Modal>
      )}
      <section className="panel" data-records>
        <div className="panel-head">
          <h2>Endpoints</h2>
        </div>
        {endpoints.length > 0 && (
          <ListToolbar
            label="Endpoints"
            query={query}
            onQuery={setQuery}
            count={visible.length}
            total={endpoints.length}
            active={!!query}
            onReset={() => setQuery("")}
          >
            <WebhookColumns
              table="Endpoint"
              columns={endpointColumns}
              control={endpointDisplay}
            />
            <RowMenu label="Endpoint actions" buttonText="Actions">
              <button
                type="button"
                disabled={
                  busy ||
                  !visible.some(
                    (endpoint) =>
                      endpoint.enabled &&
                      selectedEndpoints.includes(endpoint.id),
                  )
                }
                onClick={() => {
                  const selected = visible.filter(
                    (endpoint) =>
                      endpoint.enabled &&
                      selectedEndpoints.includes(endpoint.id),
                  );
                  setSelectedEndpoints([]);
                  void runActions(
                    selected.map((endpoint) => ({
                      key: endpoint.id,
                      send: async () => {
                        await send(endpointURL(endpoint.id) + "/test", "POST");
                        return "Test queued.";
                      },
                    })),
                  );
                }}
              >
                Send selected test events
              </button>
            </RowMenu>
          </ListToolbar>
        )}
        {visible.length ? (
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr>
                  <th>Select</th>
                  <th>Endpoint</th>
                  {endpointColumns
                    .filter(endpointDisplay.visible)
                    .map((column) => (
                      <th key={column}>{column}</th>
                    ))}
                  <th aria-label="Actions" />
                </tr>
              </thead>
              <tbody>
                {visible.map((endpoint) => (
                  <tr key={endpoint.id}>
                    <td>
                      <input
                        aria-label={`Select ${endpoint.id}`}
                        type="checkbox"
                        checked={selectedEndpoints.includes(endpoint.id)}
                        onChange={() =>
                          setSelectedEndpoints((values) =>
                            toggleSelection(values, endpoint.id),
                          )
                        }
                      />
                    </td>
                    <td>
                      <strong>{endpoint.id}</strong>
                      <div className="webhook-secondary">
                        {endpoint.url_origin}
                      </div>
                      {rowMessages[endpoint.id] && (
                        <div className="webhook-secondary" role="status">
                          {rowMessages[endpoint.id]}
                        </div>
                      )}
                    </td>
                    {endpointDisplay.visible("Events") && (
                      <td title={endpoint.events.join(", ")}>
                        {endpoint.events.slice(0, 2).join(", ")}
                        {endpoint.events.length > 2 &&
                          ` +${endpoint.events.length - 2}`}
                      </td>
                    )}
                    {endpointDisplay.visible("State") && (
                      <td>
                        <span
                          className={
                            endpoint.enabled ? "status-on" : "status-off"
                          }
                        >
                          {endpoint.enabled ? "Enabled" : "Disabled"}
                        </span>
                      </td>
                    )}
                    {endpointDisplay.visible("Source") && (
                      <td>
                        {endpoint.source === "yaml" ? "YAML" : "API / console"}
                      </td>
                    )}
                    <td className="webhook-actions">
                      <RowMenu label={`Manage ${endpoint.id}`}>
                        <button
                          type="button"
                          disabled={busy}
                          onClick={() => edit(endpoint)}
                        >
                          Edit
                        </button>
                        <button
                          type="button"
                          disabled={busy || !endpoint.enabled}
                          onClick={() => endpointAction(endpoint, "test")}
                        >
                          Send test event
                        </button>
                        <button
                          type="button"
                          disabled={busy}
                          onClick={() => endpointAction(endpoint, "rotate")}
                        >
                          Rotate secret
                        </button>
                        <button
                          type="button"
                          disabled={busy}
                          onClick={() => endpointAction(endpoint, "toggle")}
                        >
                          {endpoint.enabled ? "Disable" : "Enable"}
                        </button>
                        <button
                          type="button"
                          disabled={busy}
                          onClick={() => endpointAction(endpoint, "delete")}
                        >
                          Delete
                        </button>
                      </RowMenu>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        ) : (
          <p>
            {!inventory
              ? "Loading endpoints…"
              : query
                ? "No endpoints match your search."
                : "No endpoints."}
          </p>
        )}
      </section>
      <details className="feature-group">
        <summary>Deliveries</summary>
        <section className="panel">
          <div className="panel-head">
            <button
              className="identity-button"
              type="button"
              onClick={() => setRefresh((value) => value + 1)}
            >
              Refresh
            </button>
          </div>
          <div
            className="list-toolbar webhook-filters"
            aria-label="Delivery filters"
          >
            <select
              aria-label="Endpoint"
              value={filters.endpoint}
              onChange={(event) => updateFilter("endpoint", event.target.value)}
            >
              <option value="">All endpoints</option>
              {filters.endpoint &&
                !endpoints.some(
                  (endpoint) => endpoint.id === filters.endpoint,
                ) && <option>{filters.endpoint}</option>}
              {endpoints.map((endpoint) => (
                <option key={endpoint.id}>{endpoint.id}</option>
              ))}
            </select>
            <select
              aria-label="Event"
              value={filters.event}
              onChange={(event) => updateFilter("event", event.target.value)}
            >
              <option value="">All events</option>
              {[...(inventory?.events ?? []), "webhook.test"].map((event) => (
                <option key={event}>{event}</option>
              ))}
            </select>
            <select
              aria-label="Status"
              value={filters.status}
              onChange={(event) => updateFilter("status", event.target.value)}
            >
              <option value="">All statuses</option>
              <option value="pending">Pending</option>
              <option value="delivered">Delivered</option>
              <option value="failed">Failed</option>
            </select>
            <WebhookColumns
              table="Delivery"
              columns={deliveryColumns}
              control={deliveryDisplay}
            />
            <RowMenu label="Delivery actions" buttonText="Actions">
              <button
                type="button"
                disabled={
                  busy ||
                  !deliveries?.items.some(
                    (delivery) =>
                      canRetry(delivery) &&
                      selectedDeliveries.includes(deliveryKey(delivery)),
                  )
                }
                onClick={() => {
                  const selected =
                    deliveries?.items.filter(
                      (delivery) =>
                        canRetry(delivery) &&
                        selectedDeliveries.includes(deliveryKey(delivery)),
                    ) ?? [];
                  setSelectedDeliveries([]);
                  void runActions(selected.map(retry));
                }}
              >
                Retry selected deliveries
              </button>
            </RowMenu>
            <span className="list-count">
              {deliveries?.items.length ?? 0} shown
            </span>
            <button
              className="identity-button"
              type="button"
              disabled={!Object.values(filters).some(Boolean)}
              onClick={() => {
                setFilters(initialFilters);
                setOffset(0);
                setDeliveries(undefined);
              }}
            >
              Clear filters
            </button>
          </div>
          {deliveryDetail && (
            <div className="identity-form">
              <div className="panel-head">
                <h3>{deliveryDetail.event}</h3>
                <button
                  className="identity-button"
                  type="button"
                  onClick={() => setDeliveryDetail(undefined)}
                >
                  Close details
                </button>
              </div>
              <dl>
                <dt>Event ID</dt>
                <dd>{deliveryDetail.event_id}</dd>
                <dt>Endpoint</dt>
                <dd>{deliveryDetail.endpoint_id}</dd>
                <dt>Result</dt>
                <dd>
                  {deliveryDetail.status}
                  {deliveryDetail.last_http_status
                    ? ` · HTTP ${deliveryDetail.last_http_status}`
                    : ""}
                </dd>
              </dl>
            </div>
          )}
          {deliveryError && (
            <div className="identity-message" role="alert">
              {deliveryError}
            </div>
          )}
          {deliveries?.items.length ? (
            <div className="table-wrap">
              <table className="data-table">
                <thead>
                  <tr>
                    <th>Select</th>
                    <th>Endpoint</th>
                    <th>Event</th>
                    {deliveryColumns
                      .filter(deliveryDisplay.visible)
                      .map((column) => (
                        <th key={column}>{column}</th>
                      ))}
                    <th aria-label="Actions" />
                  </tr>
                </thead>
                <tbody>
                  {deliveries.items.map((delivery) => {
                    const key = deliveryKey(delivery);
                    return (
                      <tr key={key}>
                        <td>
                          <input
                            aria-label={`Select delivery ${delivery.event_id}`}
                            type="checkbox"
                            disabled={!canRetry(delivery)}
                            checked={
                              selectedDeliveries.includes(key) &&
                              canRetry(delivery)
                            }
                            onChange={() =>
                              setSelectedDeliveries((values) =>
                                toggleSelection(values, key),
                              )
                            }
                          />
                        </td>
                        <td>{delivery.endpoint_id}</td>
                        <td>
                          <button
                            className="identity-link"
                            type="button"
                            onClick={() => setDeliveryDetail(delivery)}
                          >
                            {delivery.event}
                          </button>
                          <div
                            className="webhook-secondary"
                            title={delivery.event_id}
                          >
                            {delivery.event_id}
                          </div>
                          {rowMessages[key] && (
                            <div className="webhook-secondary" role="status">
                              {rowMessages[key]}
                            </div>
                          )}
                        </td>
                        {deliveryDisplay.visible("State") && (
                          <td>
                            <span
                              className={
                                delivery.status === "failed"
                                  ? "status-off"
                                  : delivery.status === "delivered"
                                    ? "status-on"
                                    : undefined
                              }
                            >
                              {delivery.status}
                            </span>
                            <div className="webhook-secondary">
                              {delivery.last_error_class?.replaceAll("_", " ")}
                            </div>
                          </td>
                        )}
                        {deliveryDisplay.visible("Attempts") && (
                          <td>{delivery.attempts}</td>
                        )}
                        {deliveryDisplay.visible("HTTP status") && (
                          <td>
                            {delivery.last_http_status ?? (
                              <span title="No HTTP response received">—</span>
                            )}
                          </td>
                        )}
                        {deliveryDisplay.visible("Queued") && (
                          <td>{time(delivery.created_at)}</td>
                        )}
                        <td className="webhook-actions">
                          {canRetry(delivery) && (
                            <RowMenu
                              label={`Manage delivery ${delivery.event_id}`}
                            >
                              <button
                                type="button"
                                disabled={busy}
                                onClick={() =>
                                  void runActions([retry(delivery)])
                                }
                              >
                                Retry
                              </button>
                            </RowMenu>
                          )}
                        </td>
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          ) : (
            <p>
              {deliveries
                ? "No deliveries match these filters."
                : "Loading deliveries…"}
            </p>
          )}
          {(offset > 0 || deliveries?.has_more) && (
            <div className="identity-actions">
              <button
                className="identity-button"
                type="button"
                disabled={offset === 0}
                onClick={() =>
                  setOffset(Math.max(0, offset - deliveryPageSize))
                }
              >
                Previous
              </button>
              <button
                className="identity-button"
                type="button"
                disabled={
                  !deliveries?.has_more || deliveries.next_offset > 10000
                }
                onClick={() => deliveries && setOffset(deliveries.next_offset)}
              >
                Next
              </button>
            </div>
          )}
        </section>
      </details>
    </div>
  );
}
