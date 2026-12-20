export type WorkerConfig = {
  scyllaHosts: string[]
  scyllaKeyspace: string
  scyllaDatacenter: string
  redisUrl: string
  s3Endpoint: string
  s3Bucket: string
  s3AccessKeyId: string
  s3SecretAccessKey: string
  activityStream: string
  consumerGroup: string
  consumerName: string
  /** Snapshots larger than this are stored in S3 instead of a Scylla blob row. */
  snapshotS3ThresholdBytes: number
  /** Compact when the tail has at least this many updates or bytes. */
  compactMinUpdates: number
  compactMinBytes: number
  /** Version retention. */
  versionMinIntervalMs: number
  gcPendingMaxAgeMs: number
  gcUnreferencedMaxAgeMs: number
  gcIntervalMs: number
}

function num(value: string | undefined, fallback: number): number {
  const n = Number(value)
  return Number.isFinite(n) && n > 0 ? n : fallback
}

export function loadConfig(): WorkerConfig {
  return {
    scyllaHosts: (process.env.SCYLLA_HOSTS ?? "localhost").split(",").map((s) => s.trim()).filter(Boolean),
    scyllaKeyspace: process.env.SCYLLA_KEYSPACE ?? "notes_ks",
    scyllaDatacenter: process.env.SCYLLA_DATACENTER ?? "datacenter1",
    redisUrl: process.env.REDIS_URL ?? "redis://localhost:6379",
    s3Endpoint: process.env.S3_ENDPOINT ?? "http://localhost:9000",
    s3Bucket: process.env.S3_BUCKET ?? "uploads",
    s3AccessKeyId: process.env.AWS_ACCESS_KEY_ID ?? "rustfsadmin",
    s3SecretAccessKey: process.env.AWS_SECRET_ACCESS_KEY ?? "rustfsadmin",
    activityStream: process.env.DOC_ACTIVITY_STREAM ?? "doc.activity",
    consumerGroup: process.env.DOC_WORKER_GROUP ?? "doc-worker",
    consumerName: process.env.DOC_WORKER_NAME ?? `worker-${process.pid}`,
    snapshotS3ThresholdBytes: num(process.env.SNAPSHOT_S3_THRESHOLD_BYTES, 1024 * 1024),
    compactMinUpdates: num(process.env.COMPACT_MIN_UPDATES, 500),
    compactMinBytes: num(process.env.COMPACT_MIN_BYTES, 512 * 1024),
    versionMinIntervalMs: num(process.env.VERSION_MIN_INTERVAL_MS, 60 * 60 * 1000),
    gcPendingMaxAgeMs: num(process.env.GC_PENDING_MAX_AGE_MS, 24 * 60 * 60 * 1000),
    gcUnreferencedMaxAgeMs: num(process.env.GC_UNREFERENCED_MAX_AGE_MS, 7 * 24 * 60 * 60 * 1000),
    gcIntervalMs: num(process.env.GC_INTERVAL_MS, 60 * 60 * 1000),
  }
}
