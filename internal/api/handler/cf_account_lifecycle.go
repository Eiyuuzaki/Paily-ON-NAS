package handler

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Eiyuuzaki/paily-on-nas/internal/db/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"gorm.io/gorm"
)

// resolveAccountTag preserves explicit bindings: the CF API round trip must
// not turn an earlier empty read into an unconditional overwrite (audit A-32).
func (h *CFHandler) resolveAccountTag(ctx context.Context, id uuid.UUID, currentTag string, visibleIDs []string, tokenHash [32]byte) (string, error) {
	if len(visibleIDs) == 0 {
		return "", errors.New("token has no account access")
	}
	visible := func(tag string) (string, error) {
		for _, candidate := range visibleIDs {
			if candidate == tag {
				return tag, nil
			}
		}
		return "", fmt.Errorf("bound CF account %s is not visible to this token", tag)
	}
	if currentTag != "" {
		return visible(currentTag)
	}
	if len(visibleIDs) != 1 {
		return "", fmt.Errorf("token sees %d CF accounts; set account_tag to bind this account", len(visibleIDs))
	}
	tag := visibleIDs[0]
	// A11: the network lookup ran outside tokenFileMu; the binding
	// write must not. Re-read the token under the rotation lock and
	// refuse to bind when the credential changed mid-flight, so a
	// stale response cannot poison the binding with the old account.
	tokenFileMu.Lock()
	currentToken, err := os.ReadFile(cfTokenPath(id))
	if err != nil {
		tokenFileMu.Unlock()
		return "", fmt.Errorf("recheck token before binding: %w", err)
	}
	if sha256.Sum256(currentToken) != tokenHash {
		tokenFileMu.Unlock()
		return "", errors.New("token changed during account lookup; binding not written")
	}
	// NULL-safe emptiness test: the column was once nullable, and `= ''`
	// alone silently matched nothing on NULL rows.
	res := h.db.WithContext(ctx).Model(&model.CFAccount{}).
		Where("id = ? AND COALESCE(account_tag, '') = ''", id).
		Update("account_tag", tag)
	if res.Error != nil {
		tokenFileMu.Unlock()
		// Preserve the existing best-effort write policy, not CAS-loss handling.
		log.Warn().Err(res.Error).Str("account", id.String()).Msg("cf: bind account tag failed")
		return tag, nil
	}
	tokenFileMu.Unlock()
	if res.RowsAffected != 0 {
		return tag, nil
	}
	// A lost CAS is not a database error: using the stale candidate would
	// bill usage to the wrong account after an explicit bind (audit A-32).
	var latest model.CFAccount
	if err := h.db.WithContext(ctx).Select("account_tag").First(&latest, "id = ?", id).Error; err != nil {
		return "", fmt.Errorf("read account binding: %w", err)
	}
	if latest.AccountTag == "" {
		return "", errors.New("account binding is still empty after automatic bind")
	}
	return visible(latest.AccountTag)
}

func cfTokenStagingPath(id uuid.UUID) string {
	return cfTokenPath(id) + ".deleting"
}

// Token deletion helpers require tokenFileMu. A same-directory rename keeps
// failed DB deletion reversible without copying credential bytes (audit A-33).
func stageTokenForDelete(id uuid.UUID) (bool, error) {
	if err := os.Rename(cfTokenPath(id), cfTokenStagingPath(id)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if err := syncTokenDir(); err != nil {
		return false, err
	}
	return true, nil
}

func restoreStagedToken(id uuid.UUID) error {
	if err := os.Rename(cfTokenStagingPath(id), cfTokenPath(id)); err != nil {
		return err
	}
	return syncTokenDir()
}

func discardStagedToken(id uuid.UUID) error {
	err := os.Remove(cfTokenStagingPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return syncTokenDir()
}

// CleanupTokenStaging reconciles interrupted deletions against committed rows
// (audit A-33). An existing official token wins so crash recovery cannot
// overwrite a credential that was replaced after a failed deletion.
func CleanupTokenStaging(ctx context.Context, db *gorm.DB) error {
	tokenFileMu.Lock()
	defer tokenFileMu.Unlock()
	dir := cfTokenDir()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read token staging directory: %w", err)
	}
	for _, entry := range entries {
		const suffix = ".token.deleting"
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), suffix) {
			continue
		}
		id, err := uuid.Parse(strings.TrimSuffix(entry.Name(), suffix))
		if err != nil {
			log.Warn().Err(err).Str("file", entry.Name()).Msg("cf: skip invalid staged token filename")
			continue
		}
		var account model.CFAccount
		err = db.WithContext(ctx).Select("id").First(&account, "id = ?", id).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("read account %s for token recovery: %w", id, err)
		}
		// Use the actual entry path: uuid.Parse also accepts noncanonical
		// spellings, whose filenames differ from id.String() (audit A-33).
		stagedPath := filepath.Join(dir, entry.Name())
		if err == nil {
			_, statErr := os.Stat(cfTokenPath(id))
			if errors.Is(statErr, os.ErrNotExist) {
				if err := os.Rename(stagedPath, cfTokenPath(id)); err != nil {
					return fmt.Errorf("restore staged token for account %s: %w", id, err)
				}
				continue
			}
			if statErr != nil {
				return fmt.Errorf("stat token for account %s: %w", id, statErr)
			}
		}
		if err := os.Remove(stagedPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("discard staged token for account %s: %w", id, err)
		}
	}
	// One directory fsync covers every rename/remove above.
	return syncTokenDir()
}
