-- Runs once, on first initialisation of the postgres data volume.
-- Creates a separate database for the destructive integration tests so they
-- never touch the main (simulated) clearset database.
CREATE DATABASE clearset_test;
