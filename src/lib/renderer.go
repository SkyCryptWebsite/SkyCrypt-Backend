/*
Minecraft Head Rendering in Rust provided by @mat-1: https://github.com/mat-1/msdsmchr
Rewritten and converted into Go by @DuckySolucky
Original TS version by @DuckySolucky: https://github.com/SkyCryptWebsite/SkyCryptv2/blob/dev/src/lib/server/helper/renderer.ts
Originally Inspired by Crafatar: https://github.com/crafatar/crafatar
*/

package lib

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"skycrypt/src/api"
	"skycrypt/src/constants"
	"skycrypt/src/localcache"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

var textureDir = "assets/static"

var headGroup singleflight.Group

// writeFileAtomic writes through a temporary file and a rename, so readers see the old file or the whole new one,
// never a half-written PNG.
func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Chmod(tmp.Name(), 0644); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}

// ErrTextureNotFound means the request names nothing we can render; routes answer it with a 404.
var ErrTextureNotFound = errors.New("texture not found")

func RenderPotion(potionType, hexColor string) ([]byte, error) {
	bottle := map[string]string{"normal": "potion.png", "splash": "splash_potion.png"}[potionType]
	if bottle == "" {
		return nil, ErrTextureNotFound
	}
	dir := filepath.Join(textureDir, "potions")
	return renderTinted(hexColor, filepath.Join(dir, "potion_overlay.png"), filepath.Join(dir, bottle))
}

func RenderArmor(armorType, hexColor string) ([]byte, error) {
	if !slices.Contains(constants.ARMOR_TYPES, armorType) {
		return nil, ErrTextureNotFound
	}
	base := filepath.Join(textureDir, "armor", "leather_"+armorType)
	return renderTinted(hexColor, base+".png", base+"_overlay.png")
}

// renderTinted multiplies the base image with a colour and draws the overlay on top. Renders aren't kept on disk: the
// colour comes from a public URL, so there could be 16.7 million files per image.
func renderTinted(hexColor, basePath, overlayPath string) ([]byte, error) {
	tint, err := hex.DecodeString(hexColor)
	if err != nil || len(tint) != 3 {
		return nil, ErrTextureNotFound
	}
	base, err := loadImage(basePath)
	if err != nil {
		return nil, fmt.Errorf("failed to load base image: %w", err)
	}
	overlay, err := loadImage(overlayPath)
	if err != nil {
		return nil, fmt.Errorf("failed to load overlay image: %w", err)
	}

	canvas := image.NewRGBA(image.Rect(0, 0, 16, 16))
	draw.Draw(canvas, canvas.Bounds(), base, image.Point{}, draw.Src)
	for i := 0; i < len(canvas.Pix); i += 4 {
		for channel, value := range tint {
			canvas.Pix[i+channel] = uint8(uint16(canvas.Pix[i+channel]) * uint16(value) / 255)
		}
	}
	draw.Draw(canvas, canvas.Bounds(), overlay, image.Point{}, draw.Over)

	var out bytes.Buffer
	if err := tintedEncoder.Encode(&out, canvas); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// tintedEncoder reuses its buffers, which are 1 MB for a 1 KB image.
var tintedEncoder = png.Encoder{BufferPool: new(pngBufferPool)}

type pngBufferPool struct{ pool sync.Pool }

func (p *pngBufferPool) Get() *png.EncoderBuffer {
	buffer, _ := p.pool.Get().(*png.EncoderBuffer)
	return buffer
}

func (p *pngBufferPool) Put(buffer *png.EncoderBuffer) { p.pool.Put(buffer) }

// failedHeads remembers textures Mojang says don't exist, so repeated requests for a bad ID don't each make a new
// call to textures.minecraft.net. Other failures aren't remembered: they may be a passing outage.
var failedHeads = localcache.NewLocalCache[struct{}](4096)

const failedHeadTTL = 10 * time.Minute

// Skin texture IDs are the hex hash at the end of a textures.minecraft.net URL; some drop leading zeros.
var headTextureIDPattern = regexp.MustCompile(`^[0-9a-f]{32,64}$`)

// RenderHead returns ErrTextureNotFound for malformed IDs and for textures Mojang doesn't have.
func RenderHead(textureId string) ([]byte, error) {
	if !headTextureIDPattern.MatchString(textureId) {
		return nil, ErrTextureNotFound
	}
	cachePath := filepath.Join(CACHE_DIR, "heads", textureId+".png")
	if data, err := os.ReadFile(cachePath); err == nil {
		return data, nil
	}
	if _, failed := failedHeads.Get(textureId); failed {
		return nil, ErrTextureNotFound
	}

	result, err, _ := headGroup.Do(textureId, func() (interface{}, error) {
		if data, err := os.ReadFile(cachePath); err == nil {
			return data, nil
		}

		response, err := api.HTTPClient.Get("https://textures.minecraft.net/texture/" + textureId)
		if err != nil {
			log.Println("Error fetching texture:", err)
			return nil, err
		}
		defer func() {
			_ = response.Body.Close()
		}()

		if response.StatusCode == http.StatusNotFound {
			return nil, ErrTextureNotFound
		}
		if response.StatusCode != http.StatusOK {
			log.Println("Error fetching texture, status code:", response.StatusCode)
			return nil, fmt.Errorf("texture fetch failed: status %d", response.StatusCode)
		}

		img, err := png.Decode(response.Body)
		if err != nil {
			log.Println("Error decoding texture:", err)
			return nil, err
		}

		var rgbaImg *image.RGBA
		switch v := img.(type) {
		case *image.RGBA:
			rgbaImg = v
		default:
			bounds := img.Bounds()
			rgbaImg = image.NewRGBA(bounds)
			draw.Draw(rgbaImg, bounds, img, bounds.Min, draw.Src)
		}

		head := To3DHead(rgbaImg)

		var buf bytes.Buffer
		if err := png.Encode(&buf, head); err != nil {
			log.Println("Error encoding head to PNG:", err)
			return nil, err
		}
		data := buf.Bytes()

		if err := os.MkdirAll(filepath.Join(CACHE_DIR, "heads"), 0755); err == nil {
			if err := writeFileAtomic(cachePath, data); err != nil {
				log.Println("Error saving head to cache:", err)
			}
		} else {
			log.Println("Error creating cache directory:", err)
		}

		return data, nil
	})

	if err != nil {
		log.Printf("Error rendering head for texture %s: %v", textureId, err)
		if errors.Is(err, ErrTextureNotFound) {
			failedHeads.Set(strings.Clone(textureId), struct{}{}, failedHeadTTL)
		}
		return nil, err
	}

	b, ok := result.([]byte)
	if !ok || b == nil {
		return nil, fmt.Errorf("unexpected head render result %T for texture %s", result, textureId)
	}
	return b, nil
}

func RenderLocalHead(cacheID string, texturePath string) []byte {
	cachePath := filepath.Join(CACHE_DIR, "heads", cacheID+".png")
	if data, err := os.ReadFile(cachePath); err == nil {
		return data
	}

	result, err, _ := headGroup.Do("local:"+cacheID, func() (interface{}, error) {
		if data, err := os.ReadFile(cachePath); err == nil {
			return data, nil
		}

		img, err := loadImage(texturePath)
		if err != nil {
			return nil, err
		}

		head := To3DHead(img)
		var buf bytes.Buffer
		if err := png.Encode(&buf, head); err != nil {
			return nil, err
		}
		data := buf.Bytes()

		if err := os.MkdirAll(filepath.Dir(cachePath), 0755); err == nil {
			if err := writeFileAtomic(cachePath, data); err != nil {
				log.Println("Error saving local head to cache:", err)
			}
		}
		return data, nil
	})
	if err != nil {
		log.Printf("Error rendering local head %s: %v", cacheID, err)
		return nil
	}

	data, ok := result.([]byte)
	if !ok {
		return nil
	}
	return data
}

const (
	SKEW_A       = 26.0 / 45.0
	SKEW_B       = SKEW_A * 2.0
	SECTION_SIZE = 8
)

var (
	TRANSFORM_TOP_BOTTOM_MATRIX = [9]float32{
		1.0, 1.0, 0.0,
		-SKEW_A, SKEW_A, 0.0,
		0.0, 0.0, 1.0,
	}
	TRANSFORM_FRONT_BACK_MATRIX = [9]float32{
		1.0, 0.0, 0.0,
		-SKEW_A, SKEW_B, SKEW_A,
		0.0, 0.0, 1.0,
	}
	TRANSFORM_RIGHT_LEFT_MATRIX = [9]float32{
		1.0, 0.0, 0.0,
		SKEW_A, SKEW_B, 0.0,
		0.0, 0.0, 1.0,
	}
)

type OverlaySectionOptions struct {
	Size       uint32
	Scale      float32
	X          uint32
	Y          uint32
	Matrix     [9]float32
	TranslateX float32
	TranslateY float32
	Flip       bool
	IsOverlay  bool
}

type Matrix [9]float32

type Point2D struct {
	X, Y float32
}

func To3DHead(img image.Image) *image.RGBA {
	size := uint32(128)

	out := image.NewRGBA(image.Rect(0, 0, int(size), int(size)))

	// Bottom overlay
	overlay3DSection(out, img, &OverlaySectionOptions{
		Size:       size,
		X:          6,
		Y:          0,
		Matrix:     TRANSFORM_TOP_BOTTOM_MATRIX,
		TranslateX: float32(size) * (-145.0 / 256.0),
		TranslateY: float32(size) * (177.0 / 256.0),
		Flip:       false,
		Scale:      float32(size / 20),
		IsOverlay:  true,
	})

	// Back overlay
	overlay3DSection(out, img, &OverlaySectionOptions{
		Size:       size,
		X:          7,
		Y:          1,
		Matrix:     TRANSFORM_FRONT_BACK_MATRIX,
		TranslateX: float32(size) * (26.0 / 256.0),
		TranslateY: float32(size) * (70.0 / 256.0),
		Flip:       false,
		Scale:      float32(size/20) * (9.0 / 8.0),
		IsOverlay:  true,
	})

	// Left overlay
	overlay3DSection(out, img, &OverlaySectionOptions{
		Size:       size,
		X:          6,
		Y:          1,
		Matrix:     TRANSFORM_RIGHT_LEFT_MATRIX,
		TranslateX: float32(size) * (231.0 / 256.0) * (8.0 / 8.1),
		TranslateY: float32(size) * (-56.0 / 256.0),
		Flip:       true,
		Scale:      float32(size/20) * (9.0 / 8.0),
		IsOverlay:  true,
	})

	// Bottom (base)
	overlay3DSection(out, img, &OverlaySectionOptions{
		Size:       size,
		X:          2,
		Y:          0,
		Matrix:     TRANSFORM_TOP_BOTTOM_MATRIX,
		TranslateX: float32(size)*(-145.0/256.0)/(8.0/8.1) + float32(size)*(10.0/256.0),
		TranslateY: float32(size) * (177.0 / 256.0),
		Flip:       false,
		Scale:      float32(size / 20),
	})

	// Back (base)
	overlay3DSection(out, img, &OverlaySectionOptions{
		Size:       size,
		X:          3,
		Y:          1,
		Matrix:     TRANSFORM_FRONT_BACK_MATRIX,
		TranslateX: float32(size)*(26.0/256.0)*(8.0/9.0) + 10,
		TranslateY: float32(size)*(70.0/256.0)*(8.0/9.0) + 12,
		Flip:       false,
		Scale:      float32(size / 20),
	})

	// Left (base)
	overlay3DSection(out, img, &OverlaySectionOptions{
		Size:       size,
		X:          0,
		Y:          1,
		Matrix:     TRANSFORM_RIGHT_LEFT_MATRIX,
		TranslateX: float32(size)*(231.0/256.0)/(8.0/8.1) - float32(size)*(10.0/256.0) - 45,
		TranslateY: float32(size)*(-56.0/256.0) + 6,
		Flip:       false,
		Scale:      float32(size / 20),
	})

	// Top (base)
	overlay3DSection(out, img, &OverlaySectionOptions{
		Size:       size,
		X:          1,
		Y:          0,
		Matrix:     TRANSFORM_TOP_BOTTOM_MATRIX,
		TranslateX: float32(size) * (-40.0 / 256.0),
		TranslateY: float32(size) * (83.0 / 256.0),
		Flip:       false,
		Scale:      float32(size / 20),
	})

	// Front
	overlay3DSection(out, img, &OverlaySectionOptions{
		Size:       size,
		X:          1,
		Y:          1,
		Matrix:     TRANSFORM_FRONT_BACK_MATRIX,
		TranslateX: float32(size) * (132.5 / 256.0),
		TranslateY: float32(size) * (177.5 / 256.0),
		Flip:       false,
		Scale:      float32(size / 20),
	})

	// Right
	overlay3DSection(out, img, &OverlaySectionOptions{
		Size:       size,
		X:          2,
		Y:          1,
		Matrix:     TRANSFORM_RIGHT_LEFT_MATRIX,
		TranslateX: float32(size) * (121.0 / 256.0),
		TranslateY: float32(size) * (52.0 / 256.0),
		Flip:       true,
		Scale:      float32(size / 20),
	})

	// Front overlay
	overlay3DSection(out, img, &OverlaySectionOptions{
		Size:       size,
		X:          5,
		Y:          1,
		Matrix:     TRANSFORM_FRONT_BACK_MATRIX,
		TranslateX: float32(size) * (132.5 / 256.0) * (8.1 / 8.0),
		TranslateY: float32(size) * (177.5 / 256.0),
		Flip:       false,
		Scale:      float32(size/20) * (9.0 / 8.0),
		IsOverlay:  true,
	})

	// Right overlay
	overlay3DSection(out, img, &OverlaySectionOptions{
		Size:       size,
		X:          4,
		Y:          1,
		Matrix:     TRANSFORM_RIGHT_LEFT_MATRIX,
		TranslateX: float32(size) * (26.0 / 256.0) * (8.0 / 8.1),
		TranslateY: float32(size) * (52.0 / 256.0),
		Flip:       false,
		Scale:      float32(size/20) * (9.0 / 8.0),
		IsOverlay:  true,
	})

	// Top overlay
	overlay3DSection(out, img, &OverlaySectionOptions{
		Size:       size,
		X:          5,
		Y:          0,
		Matrix:     TRANSFORM_TOP_BOTTOM_MATRIX,
		TranslateX: float32(size) * (-40.0 / 256.0) * (8.0 / 8.1),
		TranslateY: float32(size) * (83.0 / 256.0) * (8.0 / 9.0),
		Flip:       false,
		Scale:      float32(size/20) * (9.0 / 8.0),
		IsOverlay:  true,
	})

	return out
}

var imageCache sync.Map

func loadImage(path string) (image.Image, error) {
	if cached, ok := imageCache.Load(path); ok {
		return cached.(image.Image), nil
	}

	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = file.Close()
	}()

	img, err := png.Decode(file)
	if err != nil {
		return nil, err
	}

	imageCache.Store(path, img)
	return img, nil
}

func cropSection(img image.Image, x, y uint32) image.Image {
	bounds := img.Bounds()
	x1 := int(x * SECTION_SIZE)
	y1 := int(y * SECTION_SIZE)

	cropped := image.NewRGBA(image.Rect(0, 0, SECTION_SIZE, SECTION_SIZE))
	for dy := 0; dy < SECTION_SIZE; dy++ {
		for dx := 0; dx < SECTION_SIZE; dx++ {
			srcX := x1 + dx
			srcY := y1 + dy

			if srcX >= bounds.Min.X && srcX < bounds.Max.X && srcY >= bounds.Min.Y && srcY < bounds.Max.Y {
				cropped.Set(dx, dy, img.At(srcX, srcY))
			}
		}
	}

	return cropped
}

func (m Matrix) Transform(p Point2D) Point2D {
	x := m[0]*p.X + m[1]*p.Y + m[2]
	y := m[3]*p.X + m[4]*p.Y + m[5]
	w := m[6]*p.X + m[7]*p.Y + m[8]

	if w != 0 {
		x /= w
		y /= w
	}

	return Point2D{X: x, Y: y}
}

func (m Matrix) Multiply(other Matrix) Matrix {
	var result Matrix
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			for k := 0; k < 3; k++ {
				result[i*3+j] += m[i*3+k] * other[k*3+j]
			}
		}
	}
	return result
}

func Scale(sx, sy float32) Matrix {
	return Matrix{
		sx, 0, 0,
		0, sy, 0,
		0, 0, 1,
	}
}

func Translate(tx, ty float32) Matrix {
	return Matrix{
		1, 0, tx,
		0, 1, ty,
		0, 0, 1,
	}
}

func blendRGBA(bottom, top color.RGBA) color.RGBA {
	if top.A == 0 {
		return bottom
	}
	if top.A == 255 {
		return top
	}

	alpha := float64(top.A) / 255.0
	invAlpha := 1.0 - alpha

	return color.RGBA{
		R: uint8(float64(top.R)*alpha + float64(bottom.R)*invAlpha),
		G: uint8(float64(top.G)*alpha + float64(bottom.G)*invAlpha),
		B: uint8(float64(top.B)*alpha + float64(bottom.B)*invAlpha),
		A: uint8(math.Min(255, float64(top.A)+float64(bottom.A)*invAlpha)),
	}
}

func fastOverlay(bottom *image.RGBA, top *image.RGBA) {
	bounds := bottom.Bounds()

	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			topColor := top.RGBAAt(x, y)

			if topColor.A == 0 {
				continue
			}

			bottomColor := bottom.RGBAAt(x, y)
			blended := blendRGBA(bottomColor, topColor)
			bottom.SetRGBA(x, y, blended)
		}
	}
}

func warpImage(src *image.RGBA, matrix Matrix, outputSize uint32) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, int(outputSize), int(outputSize)))

	det := matrix[0]*(matrix[4]*matrix[8]-matrix[5]*matrix[7]) -
		matrix[1]*(matrix[3]*matrix[8]-matrix[5]*matrix[6]) +
		matrix[2]*(matrix[3]*matrix[7]-matrix[4]*matrix[6])

	if math.Abs(float64(det)) < 1e-10 {
		return dst
	}

	invMatrix := Matrix{
		(matrix[4]*matrix[8] - matrix[5]*matrix[7]) / det,
		(matrix[2]*matrix[7] - matrix[1]*matrix[8]) / det,
		(matrix[1]*matrix[5] - matrix[2]*matrix[4]) / det,
		(matrix[5]*matrix[6] - matrix[3]*matrix[8]) / det,
		(matrix[0]*matrix[8] - matrix[2]*matrix[6]) / det,
		(matrix[2]*matrix[3] - matrix[0]*matrix[5]) / det,
		(matrix[3]*matrix[7] - matrix[4]*matrix[6]) / det,
		(matrix[1]*matrix[6] - matrix[0]*matrix[7]) / det,
		(matrix[0]*matrix[4] - matrix[1]*matrix[3]) / det,
	}

	srcBounds := src.Bounds()

	for y := 0; y < int(outputSize); y++ {
		for x := 0; x < int(outputSize); x++ {
			srcPoint := invMatrix.Transform(Point2D{X: float32(x), Y: float32(y)})

			srcX := int(math.Round(float64(srcPoint.X)))
			srcY := int(math.Round(float64(srcPoint.Y)))

			if srcX >= srcBounds.Min.X && srcX < srcBounds.Max.X &&
				srcY >= srcBounds.Min.Y && srcY < srcBounds.Max.Y {
				// Same bytes as dst.Set(src.At()), without boxing a color per pixel.
				si, di := src.PixOffset(srcX, srcY), dst.PixOffset(x, y)
				copy(dst.Pix[di:di+4], src.Pix[si:si+4])
			}
		}
	}

	return dst
}

func isSectionFullyOpaque(img *image.RGBA) bool {
	bounds := img.Bounds()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if img.RGBAAt(x, y).A != 255 {
				return false
			}
		}
	}
	return true
}

func overlay3DSection(out *image.RGBA, skin image.Image, opts *OverlaySectionOptions) {
	section := cropSection(skin, opts.X, opts.Y)

	sectionRGBA, ok := section.(*image.RGBA)
	if !ok {
		bounds := section.Bounds()
		sectionRGBA = image.NewRGBA(bounds)
		draw.Draw(sectionRGBA, bounds, section, bounds.Min, draw.Src)
	}

	// Skip overlay sections that are fully opaque — this happens with old 64x32 skins
	// where the hat area is filled with opaque white junk data
	if opts.IsOverlay && isSectionFullyOpaque(sectionRGBA) {
		return
	}

	baseMatrix := Matrix(opts.Matrix)
	translateMatrix := Translate(opts.TranslateX, opts.TranslateY)

	scaleX := opts.Scale
	if opts.Flip {
		scaleX = -scaleX
	}
	scaleMatrix := Scale(scaleX, opts.Scale)

	finalMatrix := baseMatrix.Multiply(translateMatrix).Multiply(scaleMatrix)

	sectionWarped := warpImage(sectionRGBA, finalMatrix, opts.Size)

	fastOverlay(out, sectionWarped)
}
