-- SPDX-License-Identifier: EUPL-1.2
-- What a format's index says of an asset (a Helm chart's Chart.yaml, a NuGet nuspec...), kept at upload so the
-- index is computed from the database and never outlives a deleted asset.
ALTER TABLE assets ADD COLUMN attributes jsonb;
