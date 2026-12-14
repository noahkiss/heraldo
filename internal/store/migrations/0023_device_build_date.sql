-- When the device's installed build was made, as the app reports it. NULL
-- when the app did not report one. The server raises an incident when it
-- is old: a TestFlight build expires 90 days after upload.
ALTER TABLE devices ADD COLUMN build_date TEXT;
