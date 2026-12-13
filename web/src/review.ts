// Entry point for the review screen bundle. For now it only shows that the
// bundle loaded and that the server is healthy.

interface Health {
  status: string;
  database: string;
}

async function showStatus(target: HTMLElement): Promise<void> {
  try {
    const response = await fetch("/healthz");
    const health = (await response.json()) as Health;
    target.textContent = `Server ${health.status}, database ${health.database}.`;
  } catch {
    target.textContent = "Server unreachable.";
  }
}

const status = document.getElementById("status");
if (status) {
  void showStatus(status);
}
