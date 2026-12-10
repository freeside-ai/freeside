UPDATE devices
SET body = json_set(body, '$.scope', 'operator')
WHERE json_extract(body, '$.scope') IS NULL;

UPDATE pairing_codes
SET body = json_set(body, '$.scope', 'operator')
WHERE json_extract(body, '$.scope') IS NULL;
