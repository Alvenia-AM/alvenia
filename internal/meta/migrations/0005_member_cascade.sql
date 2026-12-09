-- SPDX-License-Identifier: EUPL-1.2
-- Deleting a repository takes it out of the groups it belongs to; the other members keep their order.
ALTER TABLE group_members
	DROP CONSTRAINT group_members_member_id_fkey,
	ADD CONSTRAINT group_members_member_id_fkey FOREIGN KEY (member_id) REFERENCES repositories (id) ON DELETE CASCADE;
