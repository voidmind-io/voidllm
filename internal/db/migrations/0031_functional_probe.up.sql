-- Migration: 0031_functional_probe.up.sql
-- Description: Add functional_probe column to models and model_deployments.
--
-- Tri-state nullable boolean controlling whether functional health probes
-- (real, billable requests) are sent for a model or deployment:
--   NULL  - not set; follow the global health_check.functional.enabled setting
--   1     - probe explicitly enabled
--   0     - never probe
-- A deployment value overrides the model value. Same shape as pii_filter
-- from 0014.

ALTER TABLE models
    ADD COLUMN functional_probe INTEGER CHECK (functional_probe IN (0, 1));

ALTER TABLE model_deployments
    ADD COLUMN functional_probe INTEGER CHECK (functional_probe IN (0, 1));
