-- v7: 投递事件回调（callback_url / callback_events）
ALTER TABLE messages ADD COLUMN callback_url TEXT;
ALTER TABLE messages ADD COLUMN callback_events TEXT;
