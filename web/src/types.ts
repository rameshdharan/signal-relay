export interface Contact {
  id: string;
  uuid?: string;
  phone_number?: string;
  username?: string;
  profile_name: string;
  contact_name: string;
  has_avatar?: boolean;
  is_self: boolean;
  updated_at: number;
}

export interface Conversation {
  id: string;
  type: 'direct' | 'group' | 'note_to_self';
  title: string;
  has_avatar?: boolean;
  last_message_id?: number;
  last_message_ts: number;
  last_message_body?: string;
  last_message_sender?: string;
  last_message_outgoing?: boolean;
  unread_count: number;
  muted: boolean;
  archived: boolean;
  updated_at: number;
  peer_phone?: string;
  peer_uuid?: string;
}

export interface Attachment {
  id: string;
  message_id: number;
  signal_attachment_id?: string;
  content_type: string;
  filename: string;
  size: number;
  width?: number;
  height?: number;
  voice_note: boolean;
  sha256?: string;
  created_at: number;
}

export interface Reaction {
  message_id: number;
  sender_id: string;
  emoji: string;
  created_at: number;
}

export interface LinkPreview {
  id: string;
  message_id: number;
  url: string;
  title: string;
  description?: string;
  site_name?: string;
  author_name?: string;
  oembed_type?: string;
  has_image?: boolean;
  image_width?: number;
  image_height?: number;
  created_at: number;
}

export interface StagedLinkPreview {
  id: string;
  url: string;
  title: string;
  description?: string;
  site_name?: string;
  author_name?: string;
  oembed_type?: string;
  has_image?: boolean;
  image_width?: number;
  image_height?: number;
}

export type DeliveryStatus = 'sending' | 'sent' | 'delivered' | 'read' | 'viewed' | 'failed';

export interface Message {
  id: number;
  conversation_id: string;
  signal_timestamp: number;
  sender_id: string;
  sender_name?: string;
  sender_has_avatar?: boolean;
  is_outgoing: boolean;
  body: string;
  quote_timestamp?: number;
  quote_author_id?: string;
  quote_author_name?: string;
  quote_body?: string;
  delivery_status: DeliveryStatus;
  is_deleted: boolean;
  is_edited?: boolean;
  edited_at?: number;
  expires_in_seconds?: number;
  client_id?: string;
  created_at: number;
  attachments?: Attachment[];
  reactions?: Reaction[];
  previews?: LinkPreview[];
}

export interface Session {
  id: string;
  label: string;
  user_agent: string;
  created_at: number;
  last_used_at: number;
  expires_at: number;
}

export interface SetupStatus {
  daemon_connected: boolean;
  linked: boolean;
  account: string;
  device_name: string;
}

export interface StagedUpload {
  id: string;
  filename: string;
  content_type: string;
  size: number;
}

export interface TypingEvent {
  conversation_id: string;
  sender_id: string;
  sender_name: string;
  action: 'STARTED' | 'STOPPED';
  timestamp: number;
}

export interface ServerEvent {
  seq?: number;
  type: string;
  data: any;
}
