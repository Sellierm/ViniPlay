package app

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/crypto/hkdf"
)

type pushError struct {
	StatusCode int
	Body       string
	msg        string
}

func (e *pushError) Error() string { return e.msg }

func b64urlDecode(s string) ([]byte, error) {
	s = strings.TrimRight(s, "=")
	s = strings.NewReplacer("+", "-", "/", "_").Replace(s)
	return base64.RawURLEncoding.DecodeString(s)
}

// sendWebPush mirrors web-push's sendNotification (aes128gcm content encoding, VAPID ES256).
func (a *App) sendWebPush(endpoint, p256dh, auth string, payload []byte, ttl int) error {
	uaPub, err := b64urlDecode(p256dh)
	if err != nil {
		return err
	}
	authSecret, err := b64urlDecode(auth)
	if err != nil {
		return err
	}
	curve := ecdh.P256()
	peer, err := curve.NewPublicKey(uaPub)
	if err != nil {
		return fmt.Errorf("The subscription p256dh value should be 65 bytes long.")
	}
	local, err := curve.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	shared, err := local.ECDH(peer)
	if err != nil {
		return err
	}
	asPub := local.PublicKey().Bytes()
	info := append([]byte("WebPush: info\x00"), uaPub...)
	info = append(info, asPub...)
	ikm := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, shared, authSecret, info), ikm); err != nil {
		return err
	}
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	cek := make([]byte, 16)
	nonce := make([]byte, 12)
	_, _ = io.ReadFull(hkdf.New(sha256.New, ikm, salt, []byte("Content-Encoding: aes128gcm\x00")), cek)
	_, _ = io.ReadFull(hkdf.New(sha256.New, ikm, salt, []byte("Content-Encoding: nonce\x00")), nonce)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain := append(append([]byte{}, payload...), 0x02)
	ct := gcm.Seal(nil, nonce, plain, nil)
	var body bytes.Buffer
	body.Write(salt)
	rs := make([]byte, 4)
	binary.BigEndian.PutUint32(rs, 4096)
	body.Write(rs)
	body.WriteByte(byte(len(asPub)))
	body.Write(asPub)
	body.Write(ct)

	jwt, err := a.vapidJWT(endpoint)
	if err != nil {
		return err
	}
	req, err := http.NewRequest("POST", endpoint, &body)
	if err != nil {
		return err
	}
	req.Header.Set("TTL", fmt.Sprint(ttl))
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Authorization", "vapid t="+jwt+", k="+a.vapid.PublicKey)
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &pushError{StatusCode: resp.StatusCode, Body: string(rb), msg: "Received unexpected response code"}
	}
	return nil
}

func (a *App) vapidJWT(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	d, err := b64urlDecode(a.vapid.PrivateKey)
	if err != nil {
		return "", err
	}
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), d)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims := enc.EncodeToString([]byte(JSONStringify(Obj("aud", u.Scheme+"://"+u.Host, "exp", time.Now().Add(12*time.Hour).Unix(), "sub", a.vapidContact))))
	signing := header + "." + claims
	h := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, key, h[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signing + "." + enc.EncodeToString(sig), nil
}

var _ = big.NewInt

// checkAndSendNotifications mirrors src/notifications.js (run every 60 s).
func (a *App) checkAndSendNotifications() {
	log.Println("[PUSH_CHECKER] Running scheduled notification check for all devices.")
	now := time.Now()
	nowIso := isoTime(now)
	cutoff := isoTime(now.Add(-24 * time.Hour))
	if _, n, err := a.db.Run(`UPDATE notification_deliveries SET status = 'expired', updatedAt = ? WHERE status = 'pending' AND notification_id IN (SELECT id FROM notifications WHERE notificationTime < ?)`, nowIso, cutoff); err != nil {
		log.Printf("[PUSH_CHECKER_CLEANUP] Error expiring old notifications: %v", err)
	} else if n > 0 {
		log.Printf("[PUSH_CHECKER_CLEANUP] Expired %d old notification deliveries.", n)
	}
	rows, err := a.db.All(`SELECT d.id as delivery_id, d.status, n.*, s.id as subscription_id, s.endpoint, s.p256dh, s.auth
		FROM notification_deliveries d JOIN notifications n ON d.notification_id = n.id JOIN push_subscriptions s ON d.subscription_id = s.id
		WHERE d.status = 'pending' AND n.notificationTime <= ?`, nowIso)
	if err != nil {
		log.Printf("[PUSH_CHECKER] Unhandled error in checkAndSendNotifications: %v", err)
		return
	}
	if len(rows) == 0 {
		return
	}
	log.Printf("[PUSH_CHECKER] Found %d due notification deliveries to process.", len(rows))
	for _, d := range rows {
		log.Printf("[PUSH_CHECKER] Processing delivery ID %s for program %q to subscription %s.", JSString(d.Get("delivery_id")), JSString(d.Get("programTitle")), JSString(d.Get("subscription_id")))
		logo := d.Get("channelLogo")
		if !Truthy(logo) {
			logo = "https://i.imgur.com/rwa8SjI.png"
		}
		payload := JSONStringify(Obj("type", "program_reminder", "data", Obj(
			"programTitle", d.Get("programTitle"), "programStart", d.Get("programStart"), "channelName", d.Get("channelName"), "channelLogo", logo,
			"url", fmt.Sprintf("/tvguide?channelId=%s&programId=%s&programStart=%s", JSString(d.Get("channelId")), JSString(d.Get("programId")), JSString(d.Get("programStart"))))))
		go func(d OM) {
			err := a.sendWebPush(JSString(d.Get("endpoint")), JSString(d.Get("p256dh")), JSString(d.Get("auth")), []byte(payload), 86400)
			if err == nil {
				log.Printf("[PUSH_CHECKER] Successfully sent notification for delivery ID %s.", JSString(d.Get("delivery_id")))
				_, _, _ = a.db.Run("UPDATE notification_deliveries SET status = 'sent', updatedAt = ? WHERE id = ?", nowIso, d.Get("delivery_id"))
				return
			}
			pe, _ := err.(*pushError)
			code, body := 0, err.Error()
			if pe != nil {
				code, body = pe.StatusCode, pe.Body
			}
			log.Printf("[PUSH_CHECKER] Error sending notification for delivery ID %s: %d %s", JSString(d.Get("delivery_id")), code, body)
			if code == 410 || code == 404 {
				log.Printf("[PUSH_CHECKER] Subscription %s is invalid (410/404). Deleting subscription and failing deliveries.", JSString(d.Get("subscription_id")))
				a.sendSseEvent(d.Get("user_id"), "subscription-invalidated", Obj("endpoint", d.Get("endpoint"), "reason", fmt.Sprintf("Push service returned status %d.", code)))
				_, _, _ = a.db.Run("DELETE FROM push_subscriptions WHERE id = ?", d.Get("subscription_id"))
				_, _, _ = a.db.Run("UPDATE notification_deliveries SET status = 'failed', updatedAt = ? WHERE subscription_id = ? AND status = 'pending'", nowIso, d.Get("subscription_id"))
			} else {
				_, _, _ = a.db.Run("UPDATE notification_deliveries SET status = 'failed', updatedAt = ? WHERE id = ?", nowIso, d.Get("delivery_id"))
			}
		}(d)
	}
}
