/**
 * doc-worker entrypoint.
 *
 * Consumes `doc.activity` (Redis Streams; published by collab-svc on idle and
 * notes-svc on RestoreVersion):
 *   {kind: "idle", doc_id, head_seq}          -> compact + version + extract
 *   {kind: "restore", doc_id, snapshot_seq, user_id} -> CRDT diff append
 * Runs an hourly asset GC cron.
 */
import { createClient } from "redis"
import { loadConfig } from "./config.ts"
import { DocStore } from "./store.ts"
import { Jobs, type ExtractEvent } from "./jobs.ts"

const config = loadConfig()
const log = (msg: string, fields?: Record<string, unknown>) => {
  console.log(JSON.stringify({ ts: new Date().toISOString(), service: "doc-worker", msg, ...fields }))
}

async function ensureGroup(redis: ReturnType<typeof createClient>, stream: string, group: string) {
  try {
    await redis.xGroupCreate(stream, group, "0", { MKSTREAM: true })
  } catch (err) {
    const msg = String(err)
    if (!msg.includes("BUSYGROUP")) throw err
  }
}

async function main() {
  const store = new DocStore({
    hosts: config.scyllaHosts,
    keyspace: config.scyllaKeyspace,
    datacenter: config.scyllaDatacenter,
  })
  await store.connect()
  log("connected to scylla", { keyspace: config.scyllaKeyspace })

  const redis = createClient({ url: config.redisUrl })
  redis.on("error", (err) => log("redis error", { error: String(err) }))
  await redis.connect()
  await ensureGroup(redis, config.activityStream, config.consumerGroup)
  log("connected to redis; consuming", { stream: config.activityStream, group: config.consumerGroup })

  const publishExtract = async (event: ExtractEvent) => {
    // Downstream search indexer consumes `doc.index`; also keeps a latest-text
    // key for quick lookup. No PII is logged.
    await redis.xAdd("doc.index", "*", {
      doc_id: event.docId,
      snapshot_seq: String(event.snapshotSeq),
      text: event.text.slice(0, 200_000),
      headings: JSON.stringify(event.headings),
      asset_ids: JSON.stringify(event.assetIds),
    })
  }

  const jobs = new Jobs(store, config, log, publishExtract)

  const gcTimer = setInterval(() => {
    jobs
      .gcAssets()
      .then((n) => {
        if (n > 0) log("asset gc removed", { count: n })
      })
      .catch((err) => log("asset gc failed", { error: String(err) }))
  }, config.gcIntervalMs)

  let running = true
  const shutdown = async () => {
    running = false
    clearInterval(gcTimer)
    await redis.quit().catch(() => undefined)
    await store.close().catch(() => undefined)
  }
  process.on("SIGINT", () => void shutdown().then(() => process.exit(0)))
  process.on("SIGTERM", () => void shutdown().then(() => process.exit(0)))

  while (running) {
    try {
      const reply = (await redis.xReadGroup(
        config.consumerGroup,
        config.consumerName,
        [{ key: config.activityStream, id: ">" }],
        { COUNT: 16, BLOCK: 5000 },
      )) as Array<{ name: string; messages: Array<{ id: string; message: Record<string, string> }> }> | null
      if (!reply) continue
      for (const stream of reply) {
        for (const entry of stream.messages) {
          const fields = entry.message
          const kind = fields.kind
          const docId = fields.doc_id
          try {
            if (kind === "idle" && docId) {
              await jobs.onIdle(docId)
            } else if (kind === "restore" && docId) {
              const snapSeq = Number(fields.snapshot_seq ?? 0)
              const userId = fields.user_id ?? ""
              	          const restored = await jobs.restore(
	            docId,
	            snapSeq,
	            userId || "00000000-0000-0000-0000-000000000000",
	          )
	          if (restored && restored.data && restored.data.length > 0) {
	            const payload = {
	              doc_id: docId,
	              seq: String(restored.seq),
	              snapshot_seq: String(snapSeq),
	              user_id: userId,
	              data: Buffer.from(restored.data).toString("base64"),
	            }
	            await redis.xAdd("doc.restored", "*", payload).catch(() => undefined)
	            // Live fan-out to open collab rooms (collab-svc subscribes).
	            await redis.publish("doc.restored.live", JSON.stringify(payload)).catch(() => undefined)
	          }
            }
            await redis.xAck(config.activityStream, config.consumerGroup, entry.id)
          } catch (err) {
            log("job failed", { kind, docId, entryId: entry.id, error: String(err) })
          }
        }
      }
    } catch (err) {
      if (!running) break
      log("consume loop error", { error: String(err) })
      await new Promise((resolve) => setTimeout(resolve, 2000))
    }
  }
}

main().catch((err) => {
  console.error("doc-worker fatal", err)
  process.exit(1)
})
