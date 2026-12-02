import * as api from "#lib/api.svelte.ts";

export type SupportedExportMIME = "text/csv" | "application/json";

export async function exportDoseHistory(
  format: SupportedExportMIME,
  csvFormat?: "e2clicker" | "estrannaise",
) {
  const query = csvFormat ? `?format=${encodeURIComponent(csvFormat)}` : "";
  const resp = await api.fetch(`/dosage/export-doses${query}`, {
    method: "GET",
    headers: {
      Accept: format,
    },
  });

  const filename = resp.headers.get("Content-Disposition")?.split("filename=")[1] ?? "dosage.txt";
  const object = URL.createObjectURL(await resp.blob());

  const a = document.createElement("a");
  a.download = filename;
  a.href = object;
  document.body.appendChild(a);
  a.click();
  a.remove();

  // Keep the object URL alive long enough for the browser's download manager to read it.
  setTimeout(() => URL.revokeObjectURL(object), 60_000);
}
