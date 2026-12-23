package mailbox

import (
	"context"
	"encoding/json"
	"strings"
)

type CountAgent struct {
	Handle      string `json:"handle"`
	Description string `json:"description"`
}

type PairCount struct {
	Sender    string `json:"sender"`
	Recipient string `json:"recipient"`
	Count     int64  `json:"count"`
}

type MessageCounts struct {
	Agents []CountAgent `json:"agents"`
	Pairs  []PairCount  `json:"pairs"`
}

// MessageCounts resolves unambiguous active agents and counts their deliveries
// in one snapshot. Each (message sequence, recipient) is unique across retries.
func (s *Store) MessageCounts(ctx context.Context, prefix string, descriptions []string) (MessageCounts, error) {
	out := MessageCounts{Agents: []CountAgent{}, Pairs: []PairCount{}}
	if len(descriptions) == 0 || len(descriptions) > 200 {
		return out, ErrInvalid
	}
	seen := make(map[string]bool, len(descriptions))
	var eligible []string
	for _, d := range descriptions {
		if strings.TrimSpace(d) == "" || len(d) > 256 || seen[d] {
			return out, ErrInvalid
		}
		seen[d] = true
		if strings.HasPrefix(d, prefix) {
			eligible = append(eligible, d)
		}
	}
	if len(eligible) == 0 {
		return out, nil
	}
	filter, err := json.Marshal(eligible)
	if err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, `WITH peers AS (
		SELECT min(handle) AS handle, description FROM identities
		WHERE token_hash IS NOT NULL AND description IN (SELECT value FROM json_each(?))
		GROUP BY description HAVING count(*)=1 AND min(kind)='agent'
	), totals AS (
		SELECT m.sender, d.recipient, count(*) AS n
		FROM messages m JOIN deliveries d ON d.seq=m.seq
		WHERE m.sender IN (SELECT handle FROM peers)
		  -- Unary + keeps SQLite from probing the index for every peer per message.
		  AND +d.recipient IN (SELECT handle FROM peers)
		GROUP BY m.sender, d.recipient
	)
	SELECT p.handle, p.description, coalesce(t.recipient,''), coalesce(t.n,0)
	FROM peers p LEFT JOIN totals t ON t.sender=p.handle
	ORDER BY p.handle, t.recipient`, string(filter))
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var agent CountAgent
		var pair PairCount
		if err := rows.Scan(&agent.Handle, &agent.Description, &pair.Recipient, &pair.Count); err != nil {
			return out, err
		}
		if n := len(out.Agents); n == 0 || out.Agents[n-1].Handle != agent.Handle {
			out.Agents = append(out.Agents, agent)
		}
		if pair.Count > 0 {
			pair.Sender = agent.Handle
			out.Pairs = append(out.Pairs, pair)
		}
	}
	return out, rows.Err()
}
