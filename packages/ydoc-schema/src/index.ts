/**
 * Headless, isomorphic Y.Doc schema helpers shared by the browser and doc-worker.
 *
 * Y.Doc layout (frozen contract with @notes/editor-collab):
 *   blockOrder:    Y.Array<string>
 *   blockMeta:     Y.Map<Y.Map<string|number|undefined>>  (type, depth, align)
 *   blockContents: Y.Map<Y.XmlFragment> -> Y.XmlElement -> Y.XmlText
 *   app_meta:      Y.Map<any>  (schemaVersion)
 */
import * as Y from 'yjs';

export const BLOCK_ORDER = 'blockOrder';
export const BLOCK_META = 'blockMeta';
export const BLOCK_CONTENTS = 'blockContents';
export const APP_META = 'app_meta';
export const SCHEMA_VERSION = 1;

export type SlateNode = {
  id?: string;
  type?: string;
  text?: string;
  props?: Record<string, unknown>;
  children?: SlateNode[];
  [key: string]: unknown;
};

export type YooptaBlock = {
  id: string;
  type: string;
  value: SlateNode[];
  meta: { order: number; depth: number; align?: 'left' | 'center' | 'right' };
};

export type YooptaValue = Record<string, YooptaBlock>;

export function getBlockOrder(doc: Y.Doc): Y.Array<string> {
  return doc.getArray<string>(BLOCK_ORDER);
}

export function getBlockMeta(doc: Y.Doc): Y.Map<Y.Map<string | number | undefined>> {
  return doc.getMap<Y.Map<string | number | undefined>>(BLOCK_META);
}

export function getBlockContents(doc: Y.Doc): Y.Map<Y.XmlFragment> {
  return doc.getMap<Y.XmlFragment>(BLOCK_CONTENTS);
}

export function getAppMeta(doc: Y.Doc): Y.Map<unknown> {
  return doc.getMap<unknown>(APP_META);
}

function uuid(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return crypto.randomUUID();
  }
  return 'xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx'.replace(/[xy]/g, (c) => {
    const r = (Math.random() * 16) | 0;
    const v = c === 'x' ? r : (r & 0x3) | 0x8;
    return v.toString(16);
  });
}

// ── Slate <-> Yjs converters (same layout as editor-collab) ──────────────────

export function slateElementToYXmlElement(element: SlateNode): Y.XmlElement {
  const xmlElement = new Y.XmlElement(element.type || 'paragraph');
  if (element.id) xmlElement.setAttribute('id', element.id);
  if (element.props) xmlElement.setAttribute('props', JSON.stringify(element.props));

  const children = element.children || [];
  const hasTextChildren = children.some((c) => typeof c.text === 'string');
  if (hasTextChildren) {
    const xmlText = new Y.XmlText();
    let offset = 0;
    for (const child of children) {
      if (typeof child.text === 'string') {
        const { text, ...marks } = child;
        const attrs = Object.keys(marks).length > 0 ? marks : undefined;
        xmlText.insert(offset, text, attrs as Record<string, unknown> | undefined);
        offset += text.length;
      } else {
        xmlText.insertEmbed(offset, slateElementToYXmlElement(child));
        offset += 1;
      }
    }
    xmlElement.insert(0, [xmlText]);
  } else {
    for (const child of children) {
      xmlElement.insert(xmlElement.length, [slateElementToYXmlElement(child)]);
    }
  }
  return xmlElement;
}

export function yXmlElementToSlateElement(xmlElement: Y.XmlElement): SlateNode {
  const type = xmlElement.nodeName;
  const id = (xmlElement.getAttribute('id') as string) || '';
  const propsStr = xmlElement.getAttribute('props') as string | undefined;
  let props: Record<string, unknown> | undefined;
  if (propsStr) {
    try {
      props = JSON.parse(propsStr);
    } catch {
      props = undefined;
    }
  }
  const children: SlateNode[] = [];
  const firstChild = xmlElement.length > 0 ? xmlElement.get(0) : null;
  if (firstChild instanceof Y.XmlText) {
    const delta = firstChild.toDelta() as { insert: string | Y.XmlElement; attributes?: Record<string, unknown> }[];
    for (const op of delta) {
      if (typeof op.insert === 'string') {
        children.push({ text: op.insert, ...(op.attributes || {}) });
      } else if (op.insert instanceof Y.XmlElement) {
        children.push(yXmlElementToSlateElement(op.insert));
      }
    }
  } else {
    for (let i = 0; i < xmlElement.length; i += 1) {
      const child = xmlElement.get(i);
      if (child instanceof Y.XmlElement) children.push(yXmlElementToSlateElement(child));
    }
  }
  if (children.length === 0) children.push({ text: '' });
  const el: SlateNode = { id, type, children };
  if (props) el.props = props;
  return el;
}

export function yXmlFragmentToSlateValue(fragment: Y.XmlFragment): SlateNode[] {
  const out: SlateNode[] = [];
  for (let i = 0; i < fragment.length; i += 1) {
    const child = fragment.get(i);
    if (child instanceof Y.XmlElement) out.push(yXmlElementToSlateElement(child));
  }
  return out;
}

function populateFragment(fragment: Y.XmlFragment, elements: SlateNode[]): void {
  for (const element of elements) {
    fragment.insert(fragment.length, [slateElementToYXmlElement(element)]);
  }
}

// ── Public API ───────────────────────────────────────────────────────────────

const SEED_CLIENT_ID = 0x5eed0001;
const SEED_BLOCK_ID = '00000000-0000-7000-8000-000000000001';
const SEED_ELEMENT_ID = '00000000-0000-7000-8000-000000000002';
let seedUpdateCache: Uint8Array | null = null;

/**
 * Deterministic Yjs update that creates one empty paragraph block.
 * Every client that seeds a brand-new note applies the EXACT same CRDT
 * update (fixed clientID + fixed IDs), so concurrent seeds merge as a no-op
 * instead of producing duplicate blocks.
 */
export function emptySeedUpdate(): Uint8Array {
  if (seedUpdateCache) return seedUpdateCache;
  const seedDoc = new Y.Doc();
  seedDoc.clientID = SEED_CLIENT_ID;
  seedDoc.transact(() => {
    const order = getBlockOrder(seedDoc);
    const meta = getBlockMeta(seedDoc);
    const contents = getBlockContents(seedDoc);
    order.push([SEED_BLOCK_ID]);
    const metaMap = new Y.Map<string | number | undefined>();
    metaMap.set('type', 'Paragraph');
    metaMap.set('depth', 0);
    metaMap.set('align', 'left');
    meta.set(SEED_BLOCK_ID, metaMap);
    const fragment = new Y.XmlFragment();
    contents.set(SEED_BLOCK_ID, fragment);
    const para = new Y.XmlElement('paragraph');
    para.setAttribute('id', SEED_ELEMENT_ID);
    const text = new Y.XmlText();
    para.insert(0, [text]);
    fragment.insert(0, [para]);
    const appMeta = getAppMeta(seedDoc);
    appMeta.set('schemaVersion', SCHEMA_VERSION);
  });
  seedUpdateCache = Y.encodeStateAsUpdate(seedDoc);
  return seedUpdateCache;
}

/** Seed a brand-new Y.Doc with one empty paragraph block (idempotent). */
export function seedEmpty(doc: Y.Doc, origin: unknown = 'seed'): string {
  Y.applyUpdate(doc, emptySeedUpdate(), origin);
  return SEED_BLOCK_ID;
}

/** Read the whole Y.Doc as a Yoopta content value. */
export function toYooptaValue(doc: Y.Doc): YooptaValue {
  const order = getBlockOrder(doc).toArray();
  const meta = getBlockMeta(doc);
  const contents = getBlockContents(doc);
  const value: YooptaValue = {};
  order.forEach((blockId, index) => {
    const metaMap = meta.get(blockId);
    const fragment = contents.get(blockId);
    if (!metaMap || !fragment) return;
    value[blockId] = {
      id: blockId,
      type: (metaMap.get('type') as string) || 'Paragraph',
      value: yXmlFragmentToSlateValue(fragment),
      meta: {
        order: index,
        depth: (metaMap.get('depth') as number) || 0,
        align: ((metaMap.get('align') as string) || 'left') as 'left' | 'center' | 'right',
      },
    };
  });
  return value;
}

function collectText(node: SlateNode, parts: string[]): void {
  if (typeof node.text === 'string') {
    parts.push(node.text);
    return;
  }
  for (const child of node.children || []) collectText(child, parts);
  parts.push('\n');
}

/** Plaintext extraction for search indexing. */
export function toPlainText(doc: Y.Doc): string {
  const value = toYooptaValue(doc);
  const parts: string[] = [];
  Object.values(value)
    .sort((a, b) => a.meta.order - b.meta.order)
    .forEach((block) => {
      for (const node of block.value) collectText(node, parts);
    });
  return parts.join('').replace(/\n{3,}/g, '\n\n').trim();
}

/** Collect all `asset://{id}` references from block content and props. */
export function extractAssetIds(doc: Y.Doc): string[] {
  const ids = new Set<string>();
  const visit = (node: unknown): void => {
    if (typeof node === 'string') {
      const m = /^asset:\/\/([0-9a-fA-F-]{36})$/.exec(node);
      if (m) ids.add(m[1]);
      return;
    }
    if (Array.isArray(node)) {
      node.forEach(visit);
      return;
    }
    if (node && typeof node === 'object') {
      Object.values(node as Record<string, unknown>).forEach(visit);
    }
  };
  visit(toYooptaValue(doc));
  return [...ids];
}

function lcsIds(a: string[], b: string[]): Set<string> {
  const n = a.length;
  const m = b.length;
  const dp: number[][] = Array.from({ length: n + 1 }, () => new Array(m + 1).fill(0));
  for (let i = n - 1; i >= 0; i -= 1) {
    for (let j = m - 1; j >= 0; j -= 1) {
      dp[i][j] = a[i] === b[j] ? dp[i + 1][j + 1] + 1 : Math.max(dp[i + 1][j], dp[i][j + 1]);
    }
  }
  const common = new Set<string>();
  let i = 0;
  let j = 0;
  while (i < n && j < m) {
    if (a[i] === b[j]) {
      common.add(a[i]);
      i += 1;
      j += 1;
    } else if (dp[i + 1][j] >= dp[i][j + 1]) {
      i += 1;
    } else {
      j += 1;
    }
  }
  return common;
}

/**
 * Apply a whole Yoopta value as a diff transaction on the Y.Doc.
 * Used for version restore/import: creates a NEW change visible to all peers,
 * never rewrites CRDT history. Returns true when changes were made.
 */
export function applyValueDiff(doc: Y.Doc, value: YooptaValue, origin: unknown = 'restore-diff'): boolean {
  const blocks = Object.values(value).sort((a, b) => a.meta.order - b.meta.order);
  const targetOrder = blocks.map((b) => b.id);
  const order = getBlockOrder(doc);
  const meta = getBlockMeta(doc);
  const contents = getBlockContents(doc);
  const currentOrder = order.toArray();
  let changed = false;

  doc.transact(() => {
    // 1. Remove deleted blocks.
    for (const id of currentOrder) {
      if (!value[id]) {
        meta.delete(id);
        contents.delete(id);
        changed = true;
      }
    }
    // 2. Add/update meta + content.
    for (const block of blocks) {
      const existingMeta = meta.get(block.id);
      if (!existingMeta) {
        const metaMap = new Y.Map<string | number | undefined>();
        metaMap.set('type', block.type);
        metaMap.set('depth', block.meta.depth);
        metaMap.set('align', block.meta.align || 'left');
        meta.set(block.id, metaMap);
        const fragment = new Y.XmlFragment();
        contents.set(block.id, fragment);
        populateFragment(fragment, block.value || []);
        changed = true;
      } else {
        if (existingMeta.get('type') !== block.type) {
          existingMeta.set('type', block.type);
          changed = true;
        }
        if (existingMeta.get('depth') !== block.meta.depth) {
          existingMeta.set('depth', block.meta.depth);
          changed = true;
        }
        const align = block.meta.align || 'left';
        if (existingMeta.get('align') !== align) {
          existingMeta.set('align', align);
          changed = true;
        }
        const fragment = contents.get(block.id);
        if (!fragment) {
          const fresh = new Y.XmlFragment();
          contents.set(block.id, fresh);
          populateFragment(fresh, block.value || []);
          changed = true;
        } else {
          const current = yXmlFragmentToSlateValue(fragment);
          if (JSON.stringify(current) !== JSON.stringify(block.value || [])) {
            while (fragment.length > 0) fragment.delete(0, 1);
            populateFragment(fragment, block.value || []);
            changed = true;
          }
        }
      }
    }
    // 3. Reorder blockOrder with an LCS to avoid needless churn.
    const common = lcsIds(currentOrder, targetOrder);
    for (let i = currentOrder.length - 1; i >= 0; i -= 1) {
      const id = currentOrder[i];
      if (!common.has(id)) {
        order.delete(i, 1);
        changed = true;
      }
    }
    for (let i = 0; i < targetOrder.length; i += 1) {
      const id = targetOrder[i];
      if (common.has(id)) continue;
      let insertAt = i;
      const len = order.length;
      if (insertAt > len) insertAt = len;
      order.insert(insertAt, [id]);
      changed = true;
    }
  }, origin);

  return changed;
}

/** Make sure a hydrated Y.Doc has at least one block (new/empty notes). */
export function ensureContent(doc: Y.Doc): boolean {
  if (getBlockOrder(doc).length > 0) return false;
  seedEmpty(doc);
  return true;
}
