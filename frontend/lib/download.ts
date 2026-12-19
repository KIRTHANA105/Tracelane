// Saves text as a file in the browser. Call it from an event handler only (it touches the DOM).

export function saveText(filename: string, text: string, mime = "text/csv;charset=utf-8;header=present"): number {
  const blob = new Blob([text], { type: mime });
  const url = URL.createObjectURL(blob);
  const a = document.createElement("a");
  a.href = url;
  a.download = filename;
  a.rel = "noopener";
  document.body.appendChild(a);
  a.click();
  a.remove();
  // Revoke after the browser has had time to start the download.
  setTimeout(() => URL.revokeObjectURL(url), 10_000);
  return blob.size;
}
