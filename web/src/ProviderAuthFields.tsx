import type { ProviderAuth } from "./api";
import {
  authOptions,
  authTypesForProtocol,
  credentials,
  scopes,
  usesStaticSecret,
} from "./providerAuth";

export function ProviderAuthFields({
  auth,
  onChange,
  protocol,
  customEndpoint = false,
  part = "all",
}: {
  auth: ProviderAuth;
  protocol: string;
  customEndpoint?: boolean;
  // "type" renders only the method selector, "details" the fields the chosen
  // method needs; the form places them apart (essentials first).
  part?: "all" | "type" | "details";
  onChange: (auth: ProviderAuth) => void;
}) {
  const set = (field: keyof ProviderAuth, value: string) =>
    onChange({ ...auth, [field]: value });
  const has = (field: keyof ProviderAuth) =>
    (authOptions[auth.type] || []).includes(field);
  const showType = part !== "details";
  const showDetails = part !== "type";
  return (
    <>
      {showType && (
        <label>
          Authentication
          <select
            value={auth.type}
            // A new type starts empty: the credential sources, scopes and
            // regions of one type are refused by the others.
            onChange={(e) => onChange({ type: e.target.value })}
            aria-label="Authentication"
          >
            {authTypesForProtocol(protocol).map((type) => (
              <option key={type} value={type}>
                {
                  (
                    {
                      bearer: "API key (protocol default header)",
                      header: "API key in a custom header",
                      none: "None (self-hosted runtime)",
                      azure_entra: "Microsoft Entra ID",
                      gcp_adc: "Google Application Default Credentials",
                      aws_sigv4: "AWS SigV4 (IAM role)",
                      oci_api_key: "OCI API key (config file)",
                      ibm_iam: "IBM Cloud API key (IAM token)",
                      oauth_client_credentials: "OAuth client credentials",
                      client_subscription:
                        "The client's own plan sign-in (subscription passthrough)",
                    } as Record<string, string>
                  )[type]
                }
              </option>
            ))}
          </select>
        </label>
      )}
      {showDetails && (
        <>
          {has("header") && (
            <label>
              Header name
              <input
                value={auth.header || ""}
                onChange={(e) => set("header", e.target.value)}
                pattern="[A-Za-z][A-Za-z0-9-]{0,63}"
                required
                placeholder="api-key"
              />
            </label>
          )}
          {has("credential") && (
            <label>
              Credential source
              <select
                value={auth.credential || ""}
                onChange={(e) => set("credential", e.target.value)}
                aria-label="Credential source"
              >
                {(credentials[auth.type] || []).map(([value, label]) => (
                  <option key={value} value={value}>
                    {label}
                  </option>
                ))}
              </select>
            </label>
          )}
          {has("scope") && (
            <label>
              Token scope
              <select
                value={auth.scope || ""}
                onChange={(e) => set("scope", e.target.value)}
                aria-label="Token scope"
              >
                {(scopes[auth.type] || []).map(([value, label]) => (
                  <option key={value} value={value}>
                    {label}
                  </option>
                ))}
              </select>
            </label>
          )}
          {has("region") && (
            <label>
              {auth.type === "oci_api_key" ? "OCI region" : "AWS region"}
              <input
                value={auth.region || ""}
                onChange={(e) => set("region", e.target.value)}
                pattern={
                  auth.type === "oci_api_key"
                    ? "[a-z]{2}-[a-z]+-[0-9]"
                    : "[a-z]{2}(-gov)?-[a-z]+-[0-9]"
                }
                required={auth.type === "aws_sigv4" && customEndpoint}
                placeholder={
                  auth.type === "oci_api_key" ? "us-chicago-1" : "us-east-1"
                }
              />
            </label>
          )}
          {has("service") && (
            <label>
              Signing service
              <input
                value={auth.service || ""}
                onChange={(e) => set("service", e.target.value)}
                pattern="bedrock|sagemaker|polly"
                placeholder={`${protocol === "sagemaker" || protocol === "polly" ? protocol : "bedrock"} (from the protocol)`}
              />
            </label>
          )}
          {has("profile") && (
            <label>
              {auth.type === "oci_api_key"
                ? "OCI config profile"
                : "AWS profile"}
              <input
                value={auth.profile || ""}
                onChange={(e) => set("profile", e.target.value)}
                pattern="[A-Za-z0-9_][A-Za-z0-9_.\-]{0,63}"
                placeholder={
                  auth.type === "oci_api_key" ? "DEFAULT" : "default"
                }
              />
            </label>
          )}
          {has("compartment") && (
            <label>
              Compartment OCID
              <input
                value={auth.compartment || ""}
                onChange={(e) => set("compartment", e.target.value)}
                placeholder="ocid1.compartment.oc1..."
              />
            </label>
          )}
          {has("project") && (
            <label>
              watsonx.ai project ID
              <input
                value={auth.project || ""}
                onChange={(e) => set("project", e.target.value)}
                required
                placeholder="00000000-0000-0000-0000-000000000000"
              />
            </label>
          )}
          {has("token_url") && (
            <label>
              OAuth token URL
              <input
                value={auth.token_url || ""}
                onChange={(e) => set("token_url", e.target.value)}
                required
                placeholder="https://<subdomain>.authentication.eu10.hana.ondemand.com/oauth/token"
              />
            </label>
          )}
          {has("client_id") && (
            <label>
              OAuth client ID
              <input
                value={auth.client_id || ""}
                onChange={(e) => set("client_id", e.target.value)}
                required
                placeholder="sb-...!b1|aicore!b5"
              />
            </label>
          )}
          {auth.type === "none" && (
            <p className="identity-wide">
              No upstream authentication is sent. Saving removes any old static
              API key.
            </p>
          )}
          {!usesStaticSecret(auth.type) && auth.type !== "none" && (
            <p className="identity-wide">
              The gateway uses its configured identity or signing profile.
              Saving removes any old static API key; endpoint trust is checked
              when you save.
            </p>
          )}
        </>
      )}
    </>
  );
}
