//go:build darwin

package vision

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

var (
	visionOnce   sync.Once
	visionInitEr error
	poolPushFn   uintptr
	poolPopFn    uintptr
)

func initVision() error {
	visionOnce.Do(func() {
		libObjc, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			visionInitEr = fmt.Errorf("load libobjc: %w", err)
			return
		}
		if _, err := purego.Dlopen("/System/Library/Frameworks/Foundation.framework/Foundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL); err != nil {
			visionInitEr = fmt.Errorf("load Foundation: %w", err)
			return
		}
		if _, err := purego.Dlopen("/System/Library/Frameworks/Vision.framework/Vision", purego.RTLD_LAZY|purego.RTLD_GLOBAL); err != nil {
			visionInitEr = fmt.Errorf("load Vision: %w", err)
			return
		}
		poolPushFn, _ = purego.Dlsym(libObjc, "objc_autoreleasePoolPush")
		poolPopFn, _ = purego.Dlsym(libObjc, "objc_autoreleasePoolPop")
	})
	return visionInitEr
}

func withAutoreleasePool(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if poolPushFn != 0 && poolPopFn != 0 {
		p, _, _ := purego.SyscallN(poolPushFn)
		defer purego.SyscallN(poolPopFn, p)
	}
	fn()
}

func sel(name string) objc.SEL { return objc.RegisterName(name) }
func cls(name string) objc.ID  { return objc.ID(objc.GetClass(name)) }

func cstr(s string) *byte {
	b := append([]byte(s), 0)
	return &b[0]
}

func nsString(s string) objc.ID {
	return cls("NSString").Send(sel("stringWithUTF8String:"), cstr(s))
}

func goStringFromNS(id objc.ID) string {
	if id == 0 {
		return ""
	}
	p := objc.Send[unsafe.Pointer](id, sel("UTF8String"))
	if p == nil {
		return ""
	}
	n := 0
	for *(*byte)(unsafe.Add(p, n)) != 0 {
		n++
	}
	return string(unsafe.Slice((*byte)(p), n))
}

func platformAvailable() bool {
	if err := initVision(); err != nil {
		return false
	}
	return cls("VNImageRequestHandler") != 0 && cls("VNRecognizeTextRequest") != 0
}

func performVisionRequest(imageBytes []byte, buildReq func() objc.ID, readResults func(objc.ID)) error {
	if err := initVision(); err != nil {
		return fmt.Errorf("%w: %v", ErrVisionUnavailable, err)
	}
	if cls("VNImageRequestHandler") == 0 {
		return ErrVisionUnavailable
	}

	var runErr error
	withAutoreleasePool(func() {
		nsData := cls("NSData").Send(sel("dataWithBytes:length:"), unsafe.Pointer(&imageBytes[0]), uint64(len(imageBytes)))
		if nsData == 0 {
			runErr = errors.New("vision: failed to wrap image data in NSData")
			return
		}
		emptyDict := cls("NSDictionary").Send(sel("dictionary"))
		handler := cls("VNImageRequestHandler").Send(sel("alloc")).Send(sel("initWithData:options:"), nsData, emptyDict)
		if handler == 0 {
			runErr = errors.New("vision: failed to initialize VNImageRequestHandler")
			return
		}
		defer handler.Send(sel("release"))

		req := buildReq()
		if req == 0 {
			runErr = ErrVisionUnavailable
			return
		}
		defer req.Send(sel("release"))

		reqArray := cls("NSArray").Send(sel("arrayWithObject:"), req)
		var nsErr objc.ID
		ok := objc.Send[bool](handler, sel("performRequests:error:"), reqArray, unsafe.Pointer(&nsErr))
		if !ok {
			if nsErr != 0 {
				desc := goStringFromNS(nsErr.Send(sel("localizedDescription")))
				if desc != "" {
					runErr = fmt.Errorf("vision: %s", desc)
					return
				}
			}
			runErr = errors.New("vision: performRequests failed")
			return
		}
		readResults(req)
	})
	runtime.KeepAlive(imageBytes)
	return runErr
}

func platformRecognizeText(ctx context.Context, imageBytes []byte) (OCRResult, error) {
	if ctx != nil && ctx.Err() != nil {
		return OCRResult{}, ctx.Err()
	}
	var lines []string
	err := performVisionRequest(imageBytes, func() objc.ID {
		reqCls := cls("VNRecognizeTextRequest")
		if reqCls == 0 {
			return 0
		}
		req := reqCls.Send(sel("alloc")).Send(sel("init"))
		if req == 0 {
			return 0
		}
		req.Send(sel("setRecognitionLevel:"), int64(1)) // VNRequestTextRecognitionLevelAccurate
		req.Send(sel("setUsesLanguageCorrection:"), true)
		if objc.Send[bool](req, sel("respondsToSelector:"), sel("setAutomaticallyDetectsLanguage:")) {
			req.Send(sel("setAutomaticallyDetectsLanguage:"), true)
		}
		langs := [2]objc.ID{nsString("zh-Hans"), nsString("en-US")}
		langArray := cls("NSArray").Send(sel("arrayWithObjects:count:"), unsafe.Pointer(&langs[0]), uint64(len(langs)))
		if langArray != 0 {
			req.Send(sel("setRecognitionLanguages:"), langArray)
		}
		return req
	}, func(req objc.ID) {
		obsArray := req.Send(sel("results"))
		if obsArray == 0 {
			return
		}
		count := objc.Send[uint64](obsArray, sel("count"))
		for i := uint64(0); i < count; i++ {
			obs := obsArray.Send(sel("objectAtIndex:"), i)
			if obs == 0 {
				continue
			}
			cands := obs.Send(sel("topCandidates:"), uint64(1))
			if cands == 0 {
				continue
			}
			first := cands.Send(sel("firstObject"))
			if first == 0 {
				continue
			}
			txt := strings.TrimSpace(goStringFromNS(first.Send(sel("string"))))
			if txt != "" {
				lines = append(lines, txt)
			}
		}
	})
	if err != nil {
		return OCRResult{}, err
	}
	return OCRResult{
		Text:   strings.Join(lines, "\n"),
		Lines:  lines,
		Engine: "apple_vision",
	}, nil
}

func platformDetectBarcodes(ctx context.Context, imageBytes []byte) ([]BarcodeResult, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	var out []BarcodeResult
	err := performVisionRequest(imageBytes, func() objc.ID {
		reqCls := cls("VNDetectBarcodesRequest")
		if reqCls == 0 {
			return 0
		}
		return reqCls.Send(sel("alloc")).Send(sel("init"))
	}, func(req objc.ID) {
		obsArray := req.Send(sel("results"))
		if obsArray == 0 {
			return
		}
		count := objc.Send[uint64](obsArray, sel("count"))
		for i := uint64(0); i < count; i++ {
			obs := obsArray.Send(sel("objectAtIndex:"), i)
			if obs == 0 {
				continue
			}
			payload := strings.TrimSpace(goStringFromNS(obs.Send(sel("payloadStringValue"))))
			if payload == "" {
				continue
			}
			symbology := strings.TrimSpace(goStringFromNS(obs.Send(sel("symbology"))))
			out = append(out, BarcodeResult{
				Payload:   payload,
				Symbology: symbology,
			})
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
