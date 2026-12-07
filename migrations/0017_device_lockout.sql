-- Lockout per browser (ASVS V2.2.1): wrong passwords typed elsewhere lock an account for
-- strangers, but not for a browser its owner already signed in from. Each known browser has its
-- own failure counter and lockout instead.
ALTER TABLE user_known_devices
  ADD COLUMN failed_logins integer NOT NULL DEFAULT 0,
  ADD COLUMN locked_until timestamptz;
