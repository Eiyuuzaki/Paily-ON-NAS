package distribution

import "github.com/google/uuid"

// chunkUUIDs splits IDs so callers can bound the parameters in each query.
func chunkUUIDs(ids []uuid.UUID, batchSize int) [][]uuid.UUID {
	if len(ids) == 0 {
		return nil
	}
	if batchSize <= 0 {
		return [][]uuid.UUID{ids}
	}

	var chunks [][]uuid.UUID
	for len(ids) > batchSize {
		chunks = append(chunks, ids[:batchSize])
		ids = ids[batchSize:]
	}
	return append(chunks, ids)
}

// chunkStrings provides the same query bound for string-valued IDs.
func chunkStrings(ids []string, batchSize int) [][]string {
	if len(ids) == 0 {
		return nil
	}
	if batchSize <= 0 {
		return [][]string{ids}
	}

	var chunks [][]string
	for len(ids) > batchSize {
		chunks = append(chunks, ids[:batchSize])
		ids = ids[batchSize:]
	}
	return append(chunks, ids)
}
