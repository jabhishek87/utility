package main

import (
	"context"
	"fmt"
	"net/http"
	"net/mail"
	"sort"
	"strings"
	"sync"

	"google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"
)

type senderGroup struct {
	Sender string
	IDs    []string
}

// listUnreadBySender fetches all unread message ids and groups them by sender address.
// If from is non-empty, only that sender is considered.
func listUnreadBySender(srv *gmail.Service, from string) ([]*senderGroup, error) {
	query := "is:unread"
	if from != "" {
		query += " from:" + from
	}

	var ids []string
	err := srv.Users.Messages.List("me").Q(query).MaxResults(500).Pages(context.Background(),
		func(r *gmail.ListMessagesResponse) error {
			for _, m := range r.Messages {
				ids = append(ids, m.Id)
			}
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("listing unread messages: %w", err)
	}

	// Fetch the From header of each message with bounded concurrency.
	senders := make([]string, len(ids))
	sem := make(chan struct{}, 10)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	for i, id := range ids {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, id string) {
			defer wg.Done()
			defer func() { <-sem }()
			m, err := srv.Users.Messages.Get("me", id).Format("metadata").MetadataHeaders("From").Do()
			if err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = fmt.Errorf("getting message %s: %w", id, err)
				}
				mu.Unlock()
				return
			}
			senders[i] = "(unknown)"
			for _, h := range m.Payload.Headers {
				if strings.EqualFold(h.Name, "From") {
					senders[i] = parseSender(h.Value)
					break
				}
			}
		}(i, id)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}

	byID := map[string]*senderGroup{}
	for i, id := range ids {
		g, ok := byID[senders[i]]
		if !ok {
			g = &senderGroup{Sender: senders[i]}
			byID[senders[i]] = g
		}
		g.IDs = append(g.IDs, id)
	}
	groups := make([]*senderGroup, 0, len(byID))
	for _, g := range byID {
		groups = append(groups, g)
	}
	sort.Slice(groups, func(i, j int) bool {
		if len(groups[i].IDs) != len(groups[j].IDs) {
			return len(groups[i].IDs) > len(groups[j].IDs)
		}
		return groups[i].Sender < groups[j].Sender
	})
	return groups, nil
}

func parseSender(v string) string {
	if a, err := mail.ParseAddress(v); err == nil {
		return strings.ToLower(a.Address)
	}
	return strings.ToLower(strings.TrimSpace(v))
}

func markRead(srv *gmail.Service, ids []string) error {
	for start := 0; start < len(ids); start += 1000 {
		end := start + 1000
		if end > len(ids) {
			end = len(ids)
		}
		err := srv.Users.Messages.BatchModify("me", &gmail.BatchModifyMessagesRequest{
			Ids:            ids[start:end],
			RemoveLabelIds: []string{"UNREAD"},
		}).Do()
		if err != nil {
			return fmt.Errorf("marking messages as read: %w", err)
		}
	}
	return nil
}

func unreadSummary(client *http.Client, from string, mark bool) error {
	srv, err := gmail.NewService(context.Background(), option.WithHTTPClient(client))
	if err != nil {
		return fmt.Errorf("unable to retrieve Gmail client: %v", err)
	}

	groups, err := listUnreadBySender(srv, from)
	if err != nil {
		return err
	}
	if len(groups) == 0 {
		fmt.Println("No unread messages.")
		return nil
	}

	total := 0
	var all []string
	for _, g := range groups {
		fmt.Printf("%5d  %s\n", len(g.IDs), g.Sender)
		total += len(g.IDs)
		all = append(all, g.IDs...)
	}
	fmt.Printf("\nTotal unread: %d from %d senders\n", total, len(groups))

	if mark {
		if err := markRead(srv, all); err != nil {
			return err
		}
		fmt.Printf("Marked %d messages as read.\n", total)
	}
	return nil
}
