DROP INDEX IF EXISTS knowledge_chunks_hnsw_384;
DROP INDEX IF EXISTS knowledge_chunks_hnsw_768;
DROP INDEX IF EXISTS knowledge_chunks_hnsw_1024;
DROP INDEX IF EXISTS knowledge_chunks_hnsw_1536;
DROP FUNCTION IF EXISTS knowledge_vector_input(real[], integer);
