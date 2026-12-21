import type { Conversation, Message } from '../types';

const DB_NAME = 'signal-relay-cache';
const DB_VERSION = 1;

function openDB(): Promise<IDBDatabase | null> {
  if (typeof indexedDB === 'undefined') return Promise.resolve(null);
  return new Promise((resolve) => {
    try {
      const req = indexedDB.open(DB_NAME, DB_VERSION);
      req.onupgradeneeded = () => {
        const db = req.result;
        if (!db.objectStoreNames.contains('conversations')) {
          db.createObjectStore('conversations', { keyPath: 'id' });
        }
        if (!db.objectStoreNames.contains('messages')) {
          db.createObjectStore('messages', { keyPath: 'conversation_id' });
        }
      };
      req.onsuccess = () => resolve(req.result);
      req.onerror = () => resolve(null);
    } catch {
      resolve(null);
    }
  });
}

export async function saveCachedConversations(conversations: Conversation[]): Promise<void> {
  const db = await openDB();
  if (!db) return;
  return new Promise((resolve) => {
    const tx = db.transaction('conversations', 'readwrite');
    const store = tx.objectStore('conversations');
    store.clear();
    for (const c of conversations) {
      store.put(c);
    }
    tx.oncomplete = () => resolve();
    tx.onerror = () => resolve();
  });
}

export async function loadCachedConversations(): Promise<Conversation[]> {
  const db = await openDB();
  if (!db) return [];
  return new Promise((resolve) => {
    const tx = db.transaction('conversations', 'readonly');
    const req = tx.objectStore('conversations').getAll();
    req.onsuccess = () => resolve((req.result as Conversation[]) ?? []);
    req.onerror = () => resolve([]);
  });
}

export async function saveCachedMessages(conversationId: string, messages: Message[]): Promise<void> {
  const db = await openDB();
  if (!db) return;
  return new Promise((resolve) => {
    const tx = db.transaction('messages', 'readwrite');
    // Keep latest 100 messages per conversation in offline cache
    tx.objectStore('messages').put({
      conversation_id: conversationId,
      messages: messages.slice(-100),
    });
    tx.oncomplete = () => resolve();
    tx.onerror = () => resolve();
  });
}

export async function loadCachedMessages(conversationId: string): Promise<Message[]> {
  const db = await openDB();
  if (!db) return [];
  return new Promise((resolve) => {
    const tx = db.transaction('messages', 'readonly');
    const req = tx.objectStore('messages').get(conversationId);
    req.onsuccess = () => resolve((req.result?.messages as Message[]) ?? []);
    req.onerror = () => resolve([]);
  });
}

export async function clearOfflineCache(): Promise<void> {
  const db = await openDB();
  if (!db) return;
  return new Promise((resolve) => {
    const tx = db.transaction(['conversations', 'messages'], 'readwrite');
    tx.objectStore('conversations').clear();
    tx.objectStore('messages').clear();
    tx.oncomplete = () => resolve();
    tx.onerror = () => resolve();
  });
}
