import { afterEach, describe, expect, it, vi } from 'vitest';
import { RealtimeClient } from './ws';
import { api } from './client';
import type { ServerEvent } from '../types';

class MockWebSocket {
  static OPEN = 1;
  static instances: MockWebSocket[] = [];
  readyState = MockWebSocket.OPEN;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  onclose: (() => void) | null = null;
  onerror: (() => void) | null = null;
  sent: string[] = [];

  constructor(_url: string) {
    MockWebSocket.instances.push(this);
  }
  send(data: string) {
    this.sent.push(data);
  }
  close() {
    this.readyState = 3;
    this.onclose?.();
  }
}

describe('RealtimeClient cursor catch-up', () => {
  afterEach(() => {
    MockWebSocket.instances = [];
    vi.restoreAllMocks();
  });

  it('replays missed events when reconnecting with a lagging cursor', async () => {
    vi.stubGlobal('window', {
      location: { protocol: 'https:', host: 'relay.example.com' },
      setTimeout: globalThis.setTimeout.bind(globalThis),
      clearTimeout: globalThis.clearTimeout.bind(globalThis),
    });
    vi.stubGlobal('WebSocket', MockWebSocket);

    const catchUpSpy = vi.spyOn(api, 'getEventsSince').mockResolvedValue({
      latest_seq: 5,
      events: [
        { seq: 4, type: 'message.created', data: { id: 4, conversation_id: 'c1' } },
        { seq: 5, type: 'conversation.read', data: { conversation_id: 'c1' } },
      ],
    });

    const received: ServerEvent[] = [];
    const client = new RealtimeClient({
      onEvent: (ev) => received.push(ev),
    });
    client.setLastSeq(3);
    client.start();

    const ws = MockWebSocket.instances[0];
    expect(ws).toBeDefined();
    ws.onopen?.();
    await ws.onmessage?.({
      data: JSON.stringify({ type: 'connected', seq: 5, data: { latest_seq: 5 } }),
    });

    expect(catchUpSpy).toHaveBeenCalledWith(3);
    expect(received.map((e) => e.seq)).toEqual([4, 5]);
    expect(client.getLastSeq()).toBe(5);

    client.stop();
  });
});
