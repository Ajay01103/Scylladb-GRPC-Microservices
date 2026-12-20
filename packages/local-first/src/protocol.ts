/** collab.v1 wire framing helpers (binary protobuf). */
import { create, fromBinary, toBinary } from '@bufbuild/protobuf';
import {
  ClientFrameSchema,
  ServerFrameSchema,
  type ClientFrame,
  type ServerFrame,
} from '@notes/notes-proto';

export type { ClientFrame, ServerFrame };
export * from '@notes/notes-proto';

export function encodeClientFrame(frame: ClientFrame): Uint8Array {
  return toBinary(ClientFrameSchema, frame);
}

export function decodeServerFrame(data: Uint8Array): ServerFrame {
  return fromBinary(ServerFrameSchema, data);
}

export function helloFrame(cursor: number, snapshotSeq: number, awarenessClientId: bigint): ClientFrame {
  return create(ClientFrameSchema, {
    body: {
      case: 'hello',
      value: {
        protocolVersion: 1,
        cursor: BigInt(cursor),
        snapshotSeq: BigInt(snapshotSeq),
        awarenessClientId,
      },
    },
  });
}

export function pushFrame(batchId: bigint, updates: Uint8Array[]): ClientFrame {
  return create(ClientFrameSchema, {
    body: { case: 'push', value: { batchId, updates } },
  });
}

export function awarenessFrame(payload: Uint8Array): ClientFrame {
  return create(ClientFrameSchema, {
    body: { case: 'awareness', value: { payload } },
  });
}
