/*
 * Script of the hosted provider page (internal/checkout/provider.go): runs the provider's browser
 * SDK for a payment or mandate that waits for it, then leaves the page. The page the browser goes
 * to asks the provider for the result; what the SDK reports here is never trusted.
 */
import { nav } from "./nav";
import { runHandoff } from "./provider-sdk";

export function startProvider(root: HTMLElement): Promise<void> {
  const back = root.getAttribute("data-back") || "/";
  const done = root.getAttribute("data-done") || back;
  const mount = document.getElementById("pm-provider-mount") || root;
  const status = document.getElementById("pm-provider-status");
  const error = document.getElementById("pm-provider-error");
  // A browser without cookies has the page's secret in the URL: take it out before the provider's
  // script runs.
  if (window.location.search) window.history.replaceState(null, "", window.location.pathname);
  let left = false;
  const leave = (url: string) => {
    if (left) return;
    left = true;
    nav.replace(url);
  };
  const fail = () => {
    if (status) status.hidden = true;
    if (error) error.hidden = false;
  };
  let fields: Record<string, unknown>;
  try {
    fields = JSON.parse(root.getAttribute("data-handoff") || "") as Record<string, unknown>;
  } catch {
    fail();
    return Promise.resolve();
  }
  if (fields.provider === "stripe") {
    // Methods that leave the page come back through the same route.
    fields.client_payload = { ...((fields.client_payload as object) || {}), return_url: new URL(done, window.location.href).href };
  }
  return runHandoff(mount, fields, { onDone: () => leave(done), onCancel: () => leave(back), onError: fail }).then(() => {
    if (status && mount.childElementCount > 0) status.hidden = true; // the SDK shows its own form
  }, fail);
}

const root = document.getElementById("pm-provider");
if (root) void startProvider(root);
