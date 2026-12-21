import type { ServerEvent } from '../types';
import { api } from './client';

export interface RealtimeCallbacks {
  onEvent: (ev: ServerEvent) => void;
  onStatusChange?: (connected: boolean) => void;
}

export class RealtimeClient {
  private ws: WebSocket | null = null;
  private closed = false;
  private reconnectDelay = 800;
  private reconnectTimer: number | null = null;
  private lastSeq = 0;
  private focusedConvId = '';
  private callbacks: RealtimeCallbacks;

  constructor(callbacks: RealtimeCallbacks) {
    this.callbacks = callbacks;
  }

  setLastSeq(seq: number) {
    if (seq > this.lastSeq) {
      this.lastSeq = seq;
    }
  }

  getLastSeq(): number {
    return this.lastSeq;
  }

  start() {
    this.closed = false;
    this.connect();
  }

  stop() {
    this.closed = true;
    if (this.reconnectTimer !== null) {
      window.clearTimeout(this.reconnectTimer);
      this.reconnectTimer = null;
    }
    if (this.ws) {
      this.ws.close();
      this.ws = null;
    }
  }

  setFocusedConversation(conversationId: string) {
    this.focusedConvId = conversationId;
    this.sendFocus();
  }

  private sendFocus() {
    if (this.ws && this.ws.readyState === WebSocket.OPEN) {
      this.ws.send(
        JSON.stringify({
          type: 'focus',
          conversation_id: this.focusedConvId,
        }),
      );
    }
  }

  private connect() {
    if (this.closed) return;
    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    const url = `${proto}//${window.location.host}/api/v1/ws`;

    const ws = new WebSocket(url);
    this.ws = ws;

    ws.onopen = () => {
      this.reconnectDelay = 800;
      this.callbacks.onStatusChange?.(true);
      this.sendFocus();
    };

    ws.onmessage = async (msgEv) => {
      try {
        const ev = JSON.parse(msgEv.data) as ServerEvent;
        if (ev.type === 'connected') {
          const latestSeq = Number(ev.data?.latest_seq ?? ev.seq ?? 0);
          if (this.lastSeq > 0 && latestSeq > this.lastSeq) {
            await this.catchUp();
          } else if (latestSeq > this.lastSeq) {
            this.lastSeq = latestSeq;
          }
          return;
        }
        if (ev.seq && ev.seq > this.lastSeq) {
          this.lastSeq = ev.seq;
        }
        this.callbacks.onEvent(ev);
      } catch {
        // ignore malformed frames
      }
    };

    ws.onclose = () => {
      this.callbacks.onStatusChange?.(false);
      this.ws = null;
      if (!this.closed) {
        this.scheduleReconnect();
      }
    };

    ws.onerror = () => {
      ws.close();
    };
  }

  private async catchUp() {
    try {
      const res = await api.getEventsSince(this.lastSeq);
      for (const ev of res.events) {
        if (ev.seq && ev.seq > this.lastSeq) {
          this.lastSeq = ev.seq;
        }
        this.callbacks.onEvent(ev);
      }
      if (res.latest_seq > this.lastSeq) {
        this.lastSeq = res.latest_seq;
      }
    } catch {
      // will retry on next reconnect
    }
  }

  private scheduleReconnect() {
    if (this.reconnectTimer !== null) return;
    const jitter = Math.floor(Math.random() * 300);
    const delay = this.reconnectDelay + jitter;
    this.reconnectDelay = Math.min(this.reconnectDelay * 2, 15000);
    this.reconnectTimer = window.setTimeout(() => {
      this.reconnectTimer = null;
      this.connect();
    }, delay);
  }
}
