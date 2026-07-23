package operation

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

type storedJournalEntry struct {
	APIVersion          string          `json:"apiVersion"`
	Kind                string          `json:"kind"`
	EntryID             string          `json:"entryId"`
	EntryDigest         string          `json:"entryDigest"`
	OperationID         string          `json:"operationId"`
	OperationDigest     string          `json:"operationDigest"`
	Attempt             int             `json:"attempt"`
	Sequence            int             `json:"sequence"`
	PreviousEntryDigest *string         `json:"previousEntryDigest"`
	RecordedAt          string          `json:"recordedAt"`
	Payload             json.RawMessage `json:"payload"`
}

func encodeOperation(value Operation) ([]byte, error) {
	contents, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode operation: %w", err)
	}
	return append(contents, '\n'), nil
}

func decodeOperation(contents []byte) (Operation, error) {
	var value Operation
	if err := decodeStrict(contents, &value); err != nil {
		return value, fmt.Errorf("decode operation JSON: %w", err)
	}
	if err := ValidateIntegrity(value); err != nil {
		return Operation{}, fmt.Errorf("validate stored operation: %w", err)
	}
	return value, nil
}

func encodeJournalEntry(value JournalEntry) ([]byte, error) {
	contents, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode journal entry: %w", err)
	}
	return append(contents, '\n'), nil
}

func decodeJournalEntry(contents []byte, operation Operation) (JournalEntry, error) {
	var stored storedJournalEntry
	if err := decodeStrict(contents, &stored); err != nil {
		return JournalEntry{}, fmt.Errorf("decode journal entry JSON: %w", err)
	}
	var discriminator struct {
		Type string `json:"type"`
	}
	if err := decodeStrict(stored.Payload, &discriminator); err != nil {
		// The discriminator-only decode intentionally rejects unknown fields, so
		// decode it permissively after duplicate-key validation instead.
		decoder := json.NewDecoder(bytes.NewReader(stored.Payload))
		if err := decoder.Decode(&discriminator); err != nil {
			return JournalEntry{}, fmt.Errorf("decode journal payload discriminator: %w", err)
		}
	}
	var payload JournalPayload
	switch discriminator.Type {
	case PayloadClaimRecorded:
		var value ClaimRecorded
		if err := decodeStrict(stored.Payload, &value); err != nil {
			return JournalEntry{}, fmt.Errorf("decode CLAIM_RECORDED payload: %w", err)
		}
		payload = value
	case PayloadStepRunning:
		var value StepRunning
		if err := decodeStrict(stored.Payload, &value); err != nil {
			return JournalEntry{}, fmt.Errorf("decode STEP_RUNNING payload: %w", err)
		}
		payload = value
	case PayloadCommandCompleted:
		var value CommandCompleted
		if err := decodeStrict(stored.Payload, &value); err != nil {
			return JournalEntry{}, fmt.Errorf("decode COMMAND_COMPLETED payload: %w", err)
		}
		payload = value
	case PayloadStepCompleted:
		var value StepCompleted
		if err := decodeStrict(stored.Payload, &value); err != nil {
			return JournalEntry{}, fmt.Errorf("decode STEP_COMPLETED payload: %w", err)
		}
		payload = value
	case PayloadObservation:
		var value ObservationRecorded
		if err := decodeStrict(stored.Payload, &value); err != nil {
			return JournalEntry{}, fmt.Errorf("decode OBSERVATION_RECORDED payload: %w", err)
		}
		payload = value
	case PayloadOperationTerminal:
		var value OperationTerminal
		if err := decodeStrict(stored.Payload, &value); err != nil {
			return JournalEntry{}, fmt.Errorf("decode OPERATION_TERMINAL payload: %w", err)
		}
		payload = value
	default:
		return JournalEntry{}, fmt.Errorf("unknown journal payload type %q", discriminator.Type)
	}
	entry := JournalEntry{APIVersion: stored.APIVersion, Kind: stored.Kind, EntryID: stored.EntryID,
		EntryDigest: stored.EntryDigest, OperationID: stored.OperationID, OperationDigest: stored.OperationDigest,
		Attempt: stored.Attempt, Sequence: stored.Sequence, PreviousEntryDigest: stored.PreviousEntryDigest,
		RecordedAt: stored.RecordedAt, Payload: payload}
	if err := ValidateJournalEntry(entry, operation); err != nil {
		return JournalEntry{}, fmt.Errorf("validate stored journal entry: %w", err)
	}
	return entry, nil
}

func decodeStrict(contents []byte, destination any) error {
	if err := rejectDuplicateKeys(contents); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(contents))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("trailing JSON value")
		}
		return fmt.Errorf("trailing JSON data: %w", err)
	}
	return nil
}

func rejectDuplicateKeys(contents []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(contents))
	decoder.UseNumber()
	if err := walkJSONValue(decoder); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("trailing JSON value")
		}
		return err
	}
	return nil
}

func walkJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delimiter {
	case '{':
		seen := map[string]struct{}{}
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return errors.New("invalid JSON object key")
			}
			if _, found := seen[key]; found {
				return fmt.Errorf("duplicate JSON object key %q", key)
			}
			seen[key] = struct{}{}
			if err := walkJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	case '[':
		for decoder.More() {
			if err := walkJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	default:
		return errors.New("invalid JSON delimiter")
	}
}
