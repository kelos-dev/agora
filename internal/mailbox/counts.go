package mailbox

import (
	"context"
	"encoding/json"
)

type PairCount struct {
	Sender    string `json:"sender"`
	Recipient string `json:"recipient"`
	Count     int64  `json:"count"`
}

type MessageCounts struct {
	UIDs  []string    `json:"uids"`
	Pairs []PairCount `json:"pairs"`
}

// MessageCounts resolves active Session bindings and counts their deliveries
// in one snapshot. Each (message sequence, recipient) is unique across retries.
func (s *Store) MessageCounts(ctx context.Context, namespace string, uids []string) (MessageCounts, error) {
	out := MessageCounts{UIDs: []string{}, Pairs: []PairCount{}}
	filter, err := json.Marshal(uids)
	if err != nil {
		return out, err
	}
	rows, err := s.db.QueryContext(ctx, `WITH peers AS MATERIALIZED (
		SELECT uid, handle FROM kelos_sessions JOIN identities USING(handle)
		-- Look up the requested UIDs by primary key instead of scanning the namespace.
		WHERE +namespace=? AND token_hash IS NOT NULL AND uid IN (SELECT value FROM json_each(?))
	), totals AS (
		SELECT m.sender, d.recipient, count(*) AS n
		FROM messages m JOIN deliveries d ON d.seq=m.seq
		WHERE m.sender IN (SELECT handle FROM peers)
		  -- Unary + keeps SQLite from probing the index for every peer per message.
		  AND +d.recipient IN (SELECT handle FROM peers)
		GROUP BY m.sender, d.recipient
	)
	SELECT p.uid, coalesce(r.uid,''), coalesce(t.n,0)
	FROM peers p LEFT JOIN totals t ON t.sender=p.handle
	LEFT JOIN peers r ON r.handle=t.recipient
	ORDER BY p.uid, r.uid`, namespace, string(filter))
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var pair PairCount
		if err := rows.Scan(&pair.Sender, &pair.Recipient, &pair.Count); err != nil {
			return out, err
		}
		if n := len(out.UIDs); n == 0 || out.UIDs[n-1] != pair.Sender {
			out.UIDs = append(out.UIDs, pair.Sender)
		}
		if pair.Count > 0 {
			out.Pairs = append(out.Pairs, pair)
		}
	}
	return out, rows.Err()
}
