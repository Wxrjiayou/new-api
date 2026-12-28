package model

import (
	"errors"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
)

// PreserveRequestMatching keeps a host-only routing setting through older clients
// and through the relay DTO's read/modify/write cycle. Clearing requires a disabled rule.
func PreserveRequestMatching(previous, next *string) error {
	if previous == nil || *previous == "" || next == nil {
		return nil
	}
	fields := map[string]common.RawMessage{}
	if *next != "" {
		if err := common.UnmarshalJsonStr(*next, &fields); err != nil {
			return err
		}
	}
	if fields == nil {
		return errors.New("Invalid request matching rule")
	}
	if _, explicit := fields["request_matching"]; explicit {
		return nil
	}
	var before map[string]common.RawMessage
	if err := common.UnmarshalJsonStr(*previous, &before); err != nil {
		return err
	}
	if raw, ok := before["request_matching"]; ok {
		fields["request_matching"] = raw
		data, err := common.Marshal(fields)
		if err != nil {
			return err
		}
		*next = string(data)
	}
	return nil
}

// Snapshot eligible candidates before evaluating any request data outside the cache lock.
func RequestCandidates(group, name string, filters []dto.ChannelFilter) ([]*Channel, error) {
	if common.MemoryCacheEnabled {
		channelSyncLock.RLock()
		defer channelSyncLock.RUnlock()
	}
	normalized := ratio_setting.RoutingMatchModelName(name)
	for i, lookup := range []string{name, normalized} {
		if i > 0 && (lookup == "" || lookup == name) {
			break
		}
		var result []*Channel
		if common.MemoryCacheEnabled {
			ids, _ := filterCandidateIDs(group2model2channels[group][lookup], name, filters)
			for _, id := range ids {
				ch := channelsIDM[id]
				if ch == nil {
					return nil, errors.New("channel cache inconsistent")
				}
				if ch.Status == common.ChannelStatusEnabled {
					result = append(result, ch)
				}
			}
		} else {
			ids := DB.Model(&Ability{}).Select("channel_id").Where(map[string]any{"group": group, "model": lookup, "enabled": true})
			var channels []*Channel
			query := DB.Where("id IN (?) AND status = ?", ids, common.ChannelStatusEnabled)
			if len(filters) == 0 {
				query = query.Select("id", "priority", "weight", "setting", "status")
			}
			if err := query.Find(&channels).Error; err != nil {
				return nil, err
			}
			for _, ch := range channels {
				if ok, _ := ChannelSatisfiesFilters(ch, name, filters); ok {
					result = append(result, ch)
				}
			}
		}
		if len(result) > 0 {
			return result, nil
		}
	}
	return nil, nil
}

func PickRequestChannel(batch []*Channel) (*Channel, error) {
	sum := 0
	for _, ch := range batch {
		sum += ch.GetWeight()
	}
	return pickWeightedChannel(batch, sum)
}
