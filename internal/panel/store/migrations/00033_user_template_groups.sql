-- Template group IDs are stored in JSON, so the membership foreign keys do not clean them up.
-- +goose Up
UPDATE user_templates
   SET group_ids = (SELECT json_group_array(g.id ORDER BY entry.key)
                      FROM json_each(user_templates.group_ids) AS entry JOIN groups AS g ON g.id = entry.value)
 WHERE json_valid(group_ids) AND EXISTS (
    SELECT 1 FROM json_each(user_templates.group_ids) AS entry
     WHERE NOT EXISTS (SELECT 1 FROM groups WHERE id = entry.value)
 );

-- +goose StatementBegin
CREATE TRIGGER groups_clean_user_templates AFTER DELETE ON groups BEGIN
    UPDATE user_templates
       SET group_ids = (SELECT json_group_array(value ORDER BY key)
                          FROM json_each(user_templates.group_ids) WHERE value != OLD.id)
     WHERE json_valid(group_ids) AND EXISTS (
        SELECT 1 FROM json_each(user_templates.group_ids) WHERE value = OLD.id
     );
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER groups_clean_user_templates;
