ALTER TABLE file_versions
    ADD CONSTRAINT file_versions_data_check CHECK (octet_length(data) <= 8388608);

