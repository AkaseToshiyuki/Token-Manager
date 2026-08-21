CREATE TRIGGER system_metadata_master_key_id_validate_insert
BEFORE INSERT ON system_metadata
WHEN NEW.key = 'master_key_id' AND (
    length(NEW.value) != 32 OR NEW.value GLOB '*[^0-9a-f]*'
)
BEGIN
    SELECT RAISE(ABORT, 'invalid master key id');
END;

CREATE TRIGGER system_metadata_master_key_id_immutable_update
BEFORE UPDATE ON system_metadata
WHEN OLD.key = 'master_key_id' OR NEW.key = 'master_key_id'
BEGIN
    SELECT RAISE(ABORT, 'master key id is immutable');
END;

CREATE TRIGGER system_metadata_master_key_id_immutable_delete
BEFORE DELETE ON system_metadata
WHEN OLD.key = 'master_key_id'
BEGIN
    SELECT RAISE(ABORT, 'master key id is immutable');
END;
