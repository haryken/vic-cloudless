package main

import (
	"context"
	"time"

	extint "github.com/digital-dream-labs/vector-cloud/internal/proto/external_interface"

	"github.com/digital-dream-labs/vector-cloud/internal/log"
	"github.com/digital-dream-labs/vector-cloud/internal/xiaozhi"
)

func initDodgeGunHooks() {
	xiaozhi.SetDodgeGunDisplayFace(func(rgb565 []byte, durationMs uint32) error {
		const totalPixels = 17664 // 184*96
		if len(rgb565) < totalPixels*2 {
			return nil
		}
		req := &extint.DisplayFaceImageRGBRequest{
			FaceData:         rgb565,
			DurationMs:       durationMs,
			InterruptRunning: true,
		}
		chunkCount := (totalPixels + faceImagePixelsPerChunk + 1) / faceImagePixelsPerChunk
		return SendFaceDataAsChunks(req, chunkCount, faceImagePixelsPerChunk, totalPixels)
	})

	xiaozhi.SetDodgeGunPlayAnim(func(name string) error {
		release := func() {
			_, _, _ = engineProtoManager.Write(&extint.GatewayWrapper{
				OneofMessageType: &extint.GatewayWrapper_ControlRelease{
					ControlRelease: &extint.ControlRelease{},
				},
			})
		}
		_, _, err := engineProtoManager.Write(&extint.GatewayWrapper{
			OneofMessageType: &extint.GatewayWrapper_ControlRequest{
				ControlRequest: &extint.ControlRequest{
					Priority: extint.ControlRequest_OVERRIDE_BEHAVIORS,
				},
			},
		})
		if err != nil {
			log.Println("[DodgeGun] control:", err)
			return err
		}
		defer release()
		time.Sleep(120 * time.Millisecond)

		svc := &rpcService{}
		cctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		_, err = svc.PlayAnimation(cctx, &extint.PlayAnimationRequest{
			Animation: &extint.Animation{Name: name},
			Loops:     1,
		})
		if err != nil {
			log.Println("[DodgeGun] PlayAnimation:", name, err)
		}
		return err
	})
}
