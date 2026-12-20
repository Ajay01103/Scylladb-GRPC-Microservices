export function createLocalFirstWorker(): Worker {
  return new Worker(new URL("./db.worker.ts", import.meta.url), { type: "module" })
}
