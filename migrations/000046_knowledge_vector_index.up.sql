-- Keep existing real[] storage and leave unindexable legacy arrays untouched.
CREATE FUNCTION knowledge_vector_input(input real[], dimensions integer)
RETURNS real[]
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
SET search_path = pg_catalog
AS $$
    SELECT CASE
        WHEN array_ndims(input) = 1 AND cardinality(input) = dimensions THEN
            CASE WHEN array_position(input, NULL) IS NULL
                   AND array_position(input, 'NaN'::real) IS NULL
                   AND array_position(input, 'Infinity'::real) IS NULL
                   AND array_position(input, '-Infinity'::real) IS NULL
                 THEN input END
    END
$$;

DO $$
DECLARE
    vector_schema text;
    dimensions integer;
BEGIN
    SELECT n.nspname INTO vector_schema
    FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace
    WHERE e.extname = 'vector'
      AND has_schema_privilege(n.oid, 'USAGE')
      AND EXISTS (
          SELECT FROM pg_opclass o JOIN pg_am a ON a.oid = o.opcmethod
          WHERE a.amname = 'hnsw' AND o.opcname = 'vector_cosine_ops'
            AND o.opcnamespace = n.oid
      );
    IF vector_schema IS NULL THEN
        RETURN;
    END IF;
    FOREACH dimensions IN ARRAY ARRAY[384, 768, 1024, 1536] LOOP
        EXECUTE format(
            'CREATE INDEX %I ON knowledge_chunks USING hnsw
             ((knowledge_vector_input(embedding, %s)::%I.vector(%s)) %I.vector_cosine_ops)
             WHERE knowledge_vector_input(embedding, %s) IS NOT NULL',
            'knowledge_chunks_hnsw_' || dimensions, dimensions, vector_schema, dimensions, vector_schema, dimensions
        );
    END LOOP;
END
$$;
