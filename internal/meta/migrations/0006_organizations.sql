-- SPDX-License-Identifier: EUPL-1.2
-- Organizations: one instance serves several, isolated, arranged in a tree. What existed goes to the root "default".
CREATE TABLE organizations (
	id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	-- The segment of the repository addresses, unique on the instance.
	slug text NOT NULL UNIQUE,
	name text NOT NULL,
	parent_id bigint REFERENCES organizations (id),
	created_at timestamptz NOT NULL DEFAULT now(),
	CHECK (parent_id <> id)
);
CREATE INDEX organizations_parent_id ON organizations (parent_id);

INSERT INTO organizations (slug, name) VALUES ('default', 'Default');

CREATE TABLE memberships (
	user_id bigint NOT NULL REFERENCES users (id) ON DELETE CASCADE,
	organization_id bigint NOT NULL REFERENCES organizations (id) ON DELETE CASCADE,
	role text NOT NULL CHECK (role IN ('admin', 'member')),
	PRIMARY KEY (user_id, organization_id)
);
CREATE INDEX memberships_organization_id ON memberships (organization_id);

-- The administrators of the instance administer the platform, and the default organization they had.
ALTER TABLE users RENAME COLUMN admin TO platform_admin;
INSERT INTO memberships (user_id, organization_id, role)
	SELECT u.id, o.id, CASE WHEN u.platform_admin THEN 'admin' ELSE 'member' END
	FROM users u, organizations o WHERE o.slug = 'default';

-- A repository belongs to one organization; its name is unique there only.
ALTER TABLE repositories ADD COLUMN organization_id bigint REFERENCES organizations (id);
UPDATE repositories SET organization_id = (SELECT id FROM organizations WHERE slug = 'default') WHERE organization_id IS NULL;
ALTER TABLE repositories ALTER COLUMN organization_id SET NOT NULL;
ALTER TABLE repositories DROP CONSTRAINT repositories_name_key;
ALTER TABLE repositories ADD CONSTRAINT repositories_organization_id_name_key UNIQUE (organization_id, name);

-- A blob store belongs to an organization, which stores its repositories in it, as may those below it.
ALTER TABLE blob_stores ADD COLUMN organization_id bigint REFERENCES organizations (id);
UPDATE blob_stores SET organization_id = (SELECT id FROM organizations WHERE slug = 'default') WHERE organization_id IS NULL;
ALTER TABLE blob_stores ALTER COLUMN organization_id SET NOT NULL;
ALTER TABLE blob_stores DROP CONSTRAINT blob_stores_name_key;
ALTER TABLE blob_stores ADD CONSTRAINT blob_stores_organization_id_name_key UNIQUE (organization_id, name);

-- A token a user issues reaches one organization (and its descendants); a web session reaches the user's.
ALTER TABLE tokens ADD COLUMN organization_id bigint REFERENCES organizations (id) ON DELETE CASCADE;
UPDATE tokens SET organization_id = (SELECT id FROM organizations WHERE slug = 'default') WHERE kind = 'token';
ALTER TABLE tokens ADD CONSTRAINT tokens_scope CHECK ((kind = 'session') = (organization_id IS NULL));
