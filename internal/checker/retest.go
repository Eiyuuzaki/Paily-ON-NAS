package checker

import (
	"context"

	"github.com/Eiyuuzaki/paily-on-nas/internal/cfquota"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
)

func (h *Handler) claimRoundRetest(ctx context.Context, tag string, runID uuid.UUID, targets map[uuid.UUID][]uuid.UUID, generations map[uuid.UUID]uint64) {
	// B-L10: delivery remains useful when recording its claim fails.
	// The queue is untouched, so unconsumed recoveries can repeat next round.
	if err := cfquota.ClaimRetest(h.db.WithContext(ctx), tag, runID, targets, generations); err != nil {
		log.Warn().Err(err).Str("tag", tag).
			Msg("checker: retest claim failed; next round may repeat it")
	}
}

func (h *Handler) consumeRoundRetest(ctx context.Context, tag string, urgent bool, runID uuid.UUID, nodeIDs []uuid.UUID) {
	// B-L10: urgent delivery does not claim the ordinary retest snapshot.
	// Consumption is best effort after persistence, never part of its ACK.
	if urgent {
		return
	}
	if err := cfquota.ConsumeRetest(h.db.WithContext(ctx), tag, runID, nodeIDs); err != nil {
		log.Warn().Err(err).Str("tag", tag).
			Msg("checker: retest consume failed; next round may repeat it")
	}
}
