import { endpointExampleOrigin, shellQuote } from "./consoleCurl.ts";

export const endpointExampleTokens = {
  shellModel: "{{shellModel}}",
  jsonModel: "{{jsonModel}}",
  jsonProvider: "{{jsonProvider}}",
  routeModel: "{{routeModel}}",
  pathModel: "{{pathModel}}",
  version: "{{version}}",
} as const;

export type EndpointExampleToken = keyof typeof endpointExampleTokens;

// Replace tokens and the origin in one pass so user values stay literal.
const origin = shellQuote(endpointExampleOrigin).replaceAll(".", "\\.");
export const endpointExampleTokensPattern = new RegExp(
  `\\{\\{(${Object.keys(endpointExampleTokens).join("|")})\\}\\}|${origin}`,
  "g",
);
