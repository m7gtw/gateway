import type { Config } from "./api";
import type { Endpoint } from "./endpointCatalog.ts";

type KeyRoute = Pick<Endpoint, "path" | "title" | "capability" | "feature"> & {
  scope: string;
};

export function keyRouteCatalogFrom(endpoints: Endpoint[]): KeyRoute[] {
  return endpoints.flatMap(
    ({ category, scope, path, title, capability, feature }) =>
      category === "Inference" &&
      (scope?.startsWith("route:") ||
        scope?.startsWith("vector_store:") ||
        scope?.startsWith("scores:") ||
        scope?.startsWith("evals:") ||
        scope?.startsWith("prompts:") ||
        scope?.startsWith("batches:"))
        ? [{ scope, path, title, capability, feature }]
        : [],
  );
}

// Vite embeds the projection used by key and team policy forms. Positional
// fields keep the route metadata synchronous without repeating property names.
type EmbeddedKeyRoute = [
  KeyRoute["scope"],
  KeyRoute["path"],
  KeyRoute["title"],
  KeyRoute["capability"] | null,
  KeyRoute["feature"] | null,
];
declare const __KEY_ROUTE_CATALOG__: EmbeddedKeyRoute[];

let embeddedRoutes: KeyRoute[] | undefined;
function keyRoutes(): KeyRoute[] {
  return (embeddedRoutes ??= __KEY_ROUTE_CATALOG__.map(
    ([scope, path, title, capability, feature]) => ({
      scope,
      path,
      title,
      capability: capability ?? undefined,
      feature: feature ?? undefined,
    }),
  ));
}

export function keyRouteScopes(
  config: Config | null,
  routes = keyRoutes(),
): { scope: string; label: string; paths: string[] }[] {
  const unique = new Map<string, { label: string; paths: string[] }>();
  for (const route of routes) {
    if (
      inferenceFlagEnabled(route, config) &&
      (!route.feature || config?.features[route.feature])
    ) {
      const current = unique.get(route.scope) || {
        label: route.title,
        paths: [],
      };
      current.paths.push(route.path);
      unique.set(route.scope, current);
    }
  }
  return [...unique].map(([scope, value]) => ({ scope, ...value }));
}

export function inferenceFlagEnabled(
  endpoint: Pick<Endpoint, "capability">,
  config: Config | null,
): boolean {
  if (!endpoint.capability) return true;
  const flag = config?.inference_capability_flags?.[endpoint.capability];
  return Boolean(flag && config?.features[flag]);
}
