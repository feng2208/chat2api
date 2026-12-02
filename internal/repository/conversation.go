package repository

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

type Conversation struct {
	ID                     int64  `gorm:"primaryKey"`
	ExternalID             string `gorm:"size:255;uniqueIndex;not null"`
	ConversationID         string `gorm:"size:255;not null"`
	ParentMessageID        string `gorm:"size:255;not null"`
	LastAssistantMessageID string `gorm:"size:255;not null;default:''"`
	AccountEmail           string `gorm:"size:255;not null"`
	CreatedAt              string `gorm:"size:32;not null"`
	UpdatedAt              string `gorm:"size:32;not null"`
}

func (Conversation) TableName() string { return "conversations" }

func (r *Repository) ConversationByExternalID(ctx context.Context, externalID string) (Conversation, error) {
	var item Conversation
	if err := r.db.WithContext(ctx).Where("external_id = ?", externalID).First(&item).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Conversation{}, ErrNotFound
		}
		return Conversation{}, err
	}
	return item, nil
}

func (r *Repository) SaveConversation(ctx context.Context, item Conversation) (Conversation, error) {
	now := time.Now().UTC().Format(time.RFC3339)
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current Conversation
		err := tx.Where("external_id = ?", item.ExternalID).First(&current).Error
		if err == nil {
			item.ID = current.ID
			if item.CreatedAt == "" {
				item.CreatedAt = current.CreatedAt
			}
		} else if errors.Is(err, gorm.ErrRecordNotFound) {
			if item.CreatedAt == "" {
				item.CreatedAt = now
			}
		} else {
			return err
		}
		item.UpdatedAt = now
		return tx.Save(&item).Error
	})
	if err != nil {
		return Conversation{}, err
	}
	return item, nil
}
