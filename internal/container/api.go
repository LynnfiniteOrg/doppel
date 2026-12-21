package container

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultDoppelEntrypoint = "/usr/local/bin/doppel-entrypoint"
	directDoppelBinary      = "/usr/local/bin/doppel"
)

var errFallbackCLI = errors.New("fallback to docker CLI")

type dockerRunSpec struct {
	image       string
	args        []string
	codeDir     string
	mounts      []dockerMount
	env         []string
	uid         int
	gid         int
	hostPID     int
	needsPasswd bool
	name        string
}

type dockerMount struct {
	Type     string `json:"Type"`
	Source   string `json:"Source"`
	Target   string `json:"Target"`
	ReadOnly bool   `json:"ReadOnly,omitempty"`
}

type dockerImageInfo struct {
	ID     string `json:"Id"`
	Config struct {
		Entrypoint []string `json:"Entrypoint"`
	} `json:"Config"`
}

type dockerContainerCreateRequest struct {
	Image        string           `json:"Image"`
	User         string           `json:"User,omitempty"`
	Entrypoint   []string         `json:"Entrypoint,omitempty"`
	Cmd          []string         `json:"Cmd"`
	Env          []string         `json:"Env"`
	WorkingDir   string           `json:"WorkingDir,omitempty"`
	AttachStdout bool             `json:"AttachStdout"`
	AttachStderr bool             `json:"AttachStderr"`
	AttachStdin  bool             `json:"AttachStdin"`
	OpenStdin    bool             `json:"OpenStdin"`
	Tty          bool             `json:"Tty"`
	HostConfig   dockerHostConfig `json:"HostConfig"`
}

type dockerHostConfig struct {
	NetworkMode string        `json:"NetworkMode"`
	AutoRemove  bool          `json:"AutoRemove"`
	Init        *bool         `json:"Init,omitempty"`
	Mounts      []dockerMount `json:"Mounts,omitempty"`
}

type dockerCreateResponse struct {
	ID string `json:"Id"`
}

type dockerWaitResponse struct {
	StatusCode int64 `json:"StatusCode"`
	Error      *struct {
		Message string `json:"Message"`
	} `json:"Error,omitempty"`
}

type dockerErrorResponse struct {
	Message string `json:"message"`
}

type dockerAPIError struct {
	statusCode int
	message    string
}

func (e *dockerAPIError) Error() string {
	if e.message != "" {
		return fmt.Sprintf("docker API error (%d): %s", e.statusCode, e.message)
	}
	return fmt.Sprintf("docker API error (%d)", e.statusCode)
}

func resolveDockerEndpoint(ctx context.Context) (string, error) {
	if endpoint := strings.TrimSpace(os.Getenv("DOCKER_HOST")); endpoint != "" {
		if !strings.HasPrefix(endpoint, "unix://") {
			return "", fmt.Errorf("runtime requires a local Docker Unix socket, got %q", endpoint)
		}
		return endpoint, nil
	}
	if endpoint, ok := resolveDockerEndpointFromConfig(); ok {
		if !strings.HasPrefix(endpoint, "unix://") {
			return "", fmt.Errorf("runtime requires a local Docker Unix socket, got %q", endpoint)
		}
		return endpoint, nil
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		return "", fmt.Errorf("isolated runtime requires Docker and a running local Linux daemon: %w", err)
	}
	value, err := exec.CommandContext(ctx, docker, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").Output()
	if err != nil {
		return "", fmt.Errorf("cannot inspect the local Docker context: %w", err)
	}
	endpoint := strings.TrimSpace(string(value))
	if !strings.HasPrefix(endpoint, "unix://") {
		return "", fmt.Errorf("runtime requires a local Docker Unix socket, got %q", endpoint)
	}
	return endpoint, nil
}

func resolveDockerEndpointFromConfig() (string, bool) {
	cfgDir := strings.TrimSpace(os.Getenv("DOCKER_CONFIG"))
	if cfgDir == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			cfgDir = filepath.Join(home, ".docker")
		}
	}
	ctxName := strings.TrimSpace(os.Getenv("DOCKER_CONTEXT"))
	if ctxName == "" && cfgDir != "" {
		data, err := os.ReadFile(filepath.Join(cfgDir, "config.json"))
		if err == nil {
			var cfg struct {
				CurrentContext string `json:"currentContext"`
			}
			if json.Unmarshal(data, &cfg) == nil {
				ctxName = strings.TrimSpace(cfg.CurrentContext)
			}
		}
	}
	if ctxName == "" || ctxName == "default" {
		if isUnixSocket("/var/run/docker.sock") {
			return "unix:///var/run/docker.sock", true
		}
		return "", false
	}
	if cfgDir == "" {
		return "", false
	}
	sum := sha256.Sum256([]byte(ctxName))
	metaPath := filepath.Join(cfgDir, "contexts", "meta", hex.EncodeToString(sum[:]), "meta.json")
	data, err := os.ReadFile(metaPath)
	if err != nil {
		return "", false
	}
	var meta struct {
		Name      string `json:"Name"`
		Endpoints struct {
			Docker struct {
				Host string `json:"Host"`
			} `json:"docker"`
		} `json:"Endpoints"`
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return "", false
	}
	if meta.Name != "" && meta.Name != ctxName {
		return "", false
	}
	host := strings.TrimSpace(meta.Endpoints.Docker.Host)
	if host == "" {
		return "", false
	}
	return host, true
}

func isUnixSocket(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode()&os.ModeSocket != 0
}

type dockerClient struct {
	sockPath   string
	httpClient *http.Client
	mu         sync.RWMutex
	apiVersion string
}

func newDockerClient(sockPath string) *dockerClient {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sockPath)
		},
		DisableCompression: true,
	}
	return &dockerClient{
		sockPath:   sockPath,
		httpClient: &http.Client{Transport: transport},
	}
}

func (c *dockerClient) close() {
	c.httpClient.CloseIdleConnections()
}

func (c *dockerClient) urlPath(path string) string {
	c.mu.RLock()
	ver := c.apiVersion
	c.mu.RUnlock()
	if ver != "" {
		return "/v" + ver + path
	}
	return path
}

func (c *dockerClient) recordVersion(resp *http.Response) string {
	ver := strings.TrimSpace(resp.Header.Get("Api-Version"))
	if ver == "" {
		return ""
	}
	c.mu.Lock()
	if c.apiVersion == "" {
		c.apiVersion = ver
	}
	c.mu.Unlock()
	return ver
}

func (c *dockerClient) setVersion(ver string) {
	c.mu.Lock()
	c.apiVersion = ver
	c.mu.Unlock()
}

func (c *dockerClient) do(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	send := func() (*http.Response, error) {
		var bodyReader io.Reader
		if body != nil {
			bodyReader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, "http://docker"+c.urlPath(path), bodyReader)
		if err != nil {
			return nil, err
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		return c.httpClient.Do(req)
	}
	resp, err := send()
	if err != nil {
		return nil, err
	}
	ver := c.recordVersion(resp)
	if resp.StatusCode == http.StatusBadRequest && ver != "" {
		c.mu.RLock()
		cur := c.apiVersion
		c.mu.RUnlock()
		if cur != ver || !strings.HasPrefix(resp.Request.URL.Path, "/v"+ver+"/") {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			c.setVersion(ver)
			return send()
		}
	}
	return resp, nil
}

func readDockerError(resp *http.Response) error {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	var apiErr dockerErrorResponse
	msg := strings.TrimSpace(string(data))
	if json.Unmarshal(data, &apiErr) == nil && apiErr.Message != "" {
		msg = apiErr.Message
	}
	return &dockerAPIError{statusCode: resp.StatusCode, message: msg}
}

func (c *dockerClient) inspectImage(ctx context.Context, image string) (dockerImageInfo, error) {
	resp, err := c.do(ctx, http.MethodGet, "/images/"+url.PathEscape(image)+"/json", nil)
	if err != nil {
		return dockerImageInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return dockerImageInfo{}, readDockerError(resp)
	}
	var info dockerImageInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return dockerImageInfo{}, err
	}
	return info, nil
}

func (c *dockerClient) createContainer(ctx context.Context, name string, reqBody dockerContainerCreateRequest) (string, error) {
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return "", err
	}
	path := "/containers/create"
	if name != "" {
		path += "?name=" + url.QueryEscape(name)
	}
	resp, err := c.do(ctx, http.MethodPost, path, payload)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		return "", readDockerError(resp)
	}
	var created dockerCreateResponse
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		return "", err
	}
	return created.ID, nil
}

func (c *dockerClient) startContainer(ctx context.Context, id string) error {
	resp, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/start", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotModified {
		return nil
	}
	return readDockerError(resp)
}

func (c *dockerClient) waitContainer(ctx context.Context, id string) (*http.Response, error) {
	resp, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/wait?condition=next-exit", nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		err := readDockerError(resp)
		resp.Body.Close()
		return nil, err
	}
	return resp, nil
}

func (c *dockerClient) stopContainer(id string, stopSeconds int, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	path := fmt.Sprintf("/containers/%s/stop?t=%d", url.PathEscape(id), stopSeconds)
	resp, err := c.do(ctx, http.MethodPost, path, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotModified || resp.StatusCode == http.StatusNotFound {
		return nil
	}
	return readDockerError(resp)
}

func (c *dockerClient) removeContainer(id string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	resp, err := c.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id)+"?force=true", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusConflict {
		return nil
	}
	return readDockerError(resp)
}

type hijackedStream struct {
	conn   net.Conn
	reader io.Reader
	closer io.Closer
}

func (h *hijackedStream) Close() error {
	if h.closer != nil {
		_ = h.closer.Close()
	}
	return h.conn.Close()
}

func (c *dockerClient) openHijackedPOST(ctx context.Context, path string, body []byte) (*hijackedStream, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.sockPath)
	if err != nil {
		return nil, err
	}
	fullPath := c.urlPath(path)
	var reqBuf bytes.Buffer
	fmt.Fprintf(&reqBuf, "POST %s HTTP/1.1\r\n", fullPath)
	reqBuf.WriteString("Host: docker\r\n")
	reqBuf.WriteString("Connection: Upgrade\r\n")
	reqBuf.WriteString("Upgrade: tcp\r\n")
	if len(body) > 0 {
		reqBuf.WriteString("Content-Type: application/json\r\n")
	}
	fmt.Fprintf(&reqBuf, "Content-Length: %d\r\n\r\n", len(body))
	if len(body) > 0 {
		reqBuf.Write(body)
	}
	if _, err := conn.Write(reqBuf.Bytes()); err != nil {
		conn.Close()
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker"+fullPath, nil)
	if err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		return nil, err
	}
	c.recordVersion(resp)
	switch resp.StatusCode {
	case http.StatusSwitchingProtocols:
		return &hijackedStream{conn: conn, reader: br}, nil
	case http.StatusOK:
		return &hijackedStream{conn: conn, reader: resp.Body, closer: resp.Body}, nil
	default:
		apiErr := readDockerError(resp)
		resp.Body.Close()
		conn.Close()
		return nil, apiErr
	}
}

func (c *dockerClient) attachContainer(ctx context.Context, id string) (*hijackedStream, error) {
	return c.openHijackedPOST(ctx, "/containers/"+url.PathEscape(id)+"/attach?stream=1&stdout=1&stderr=1", nil)
}

func canDirectExec(img dockerImageInfo, needsPasswd bool) bool {
	return !needsPasswd && len(img.Config.Entrypoint) == 1 && img.Config.Entrypoint[0] == defaultDoppelEntrypoint
}

func buildContainerEnv(baseEnv []string, hostPID, uid, gid int, directExec bool) []string {
	env := make([]string, 0, len(baseEnv)+5)
	env = append(env,
		"DOPPEL_INTERNAL_CONTAINER=1",
		"DOPPEL_INTERNAL_HOST_PID="+strconv.Itoa(hostPID),
		"DOPPEL_INTERNAL_UID="+strconv.Itoa(uid),
		"DOPPEL_INTERNAL_GID="+strconv.Itoa(gid),
	)
	if directExec {
		env = append(env, "HOME=/tmp")
	}
	for _, entry := range baseEnv {
		if directExec && strings.HasPrefix(entry, "HOME=") {
			continue
		}
		env = append(env, entry)
	}
	return env
}

func runViaAPI(ctx context.Context, sockPath string, spec dockerRunSpec, stdout, stderr io.Writer) (int, error) {
	if !isUnixSocket(sockPath) {
		return 0, errFallbackCLI
	}
	client := newDockerClient(sockPath)
	defer client.close()

	img, err := client.inspectImage(ctx, spec.image)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		var apiErr *dockerAPIError
		if !errors.As(err, &apiErr) {
			return 0, errFallbackCLI
		}
		return 0, fmt.Errorf("isolated runtime failed (build runtime/Dockerfile locally and check Docker): %w", err)
	}

	directExec := canDirectExec(img, spec.needsPasswd)
	if sessionEnabled() && directExec {
		return runViaSession(ctx, client, img, spec, stdout, stderr)
	}

	return runOneShotViaAPI(ctx, client, spec, directExec, stdout, stderr)
}

func runOneShotViaAPI(ctx context.Context, client *dockerClient, spec dockerRunSpec, directExec bool, stdout, stderr io.Writer) (int, error) {
	initTrue := true
	createReq := dockerContainerCreateRequest{
		Image:        spec.image,
		Cmd:          spec.args,
		Env:          buildContainerEnv(spec.env, spec.hostPID, spec.uid, spec.gid, directExec),
		WorkingDir:   spec.codeDir,
		AttachStdout: true,
		AttachStderr: true,
		Tty:          false,
		HostConfig: dockerHostConfig{
			NetworkMode: "none",
			AutoRemove:  true,
			Init:        &initTrue,
			Mounts:      spec.mounts,
		},
	}
	if directExec {
		createReq.User = strconv.Itoa(spec.uid) + ":" + strconv.Itoa(spec.gid)
		createReq.Entrypoint = []string{directDoppelBinary}
	}

	id, err := client.createContainer(ctx, spec.name, createReq)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, fmt.Errorf("isolated runtime failed (build runtime/Dockerfile locally and check Docker): %w", err)
	}

	cleanupNeeded := true
	defer func() {
		if cleanupNeeded {
			_ = client.removeContainer(id, 10*time.Second)
		}
	}()

	waitCtx, waitCancel := context.WithCancel(context.Background())
	defer waitCancel()
	waitResp, err := client.waitContainer(waitCtx, id)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, fmt.Errorf("isolated runtime failed (build runtime/Dockerfile locally and check Docker): %w", err)
	}

	stream, err := client.attachContainer(ctx, id)
	if err != nil {
		waitResp.Body.Close()
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, fmt.Errorf("isolated runtime failed (build runtime/Dockerfile locally and check Docker): %w", err)
	}

	var diagnostic captureDiagnostic
	errOut := stderr
	if errOut == nil {
		errOut = io.Discard
	}
	errWriter := io.MultiWriter(errOut, &diagnostic)
	outWriter := stdout
	if outWriter == nil {
		outWriter = io.Discard
	}

	attachDone := make(chan error, 1)
	go func() {
		err := demuxDockerStream(stream.reader, outWriter, errWriter)
		_ = stream.Close()
		attachDone <- err
	}()

	type waitResult struct {
		code int
		err  error
	}
	waitDone := make(chan waitResult, 1)
	go func() {
		defer waitResp.Body.Close()
		var wr dockerWaitResponse
		if err := json.NewDecoder(waitResp.Body).Decode(&wr); err != nil {
			waitDone <- waitResult{err: err}
			return
		}
		if wr.Error != nil && wr.Error.Message != "" {
			waitDone <- waitResult{code: int(wr.StatusCode), err: errors.New(wr.Error.Message)}
			return
		}
		waitDone <- waitResult{code: int(wr.StatusCode)}
	}()

	if err := ctx.Err(); err != nil {
		waitCancel()
		_ = stream.Close()
		<-waitDone
		<-attachDone
		return 0, err
	}

	startCtx, startCancel := context.WithTimeout(context.Background(), 30*time.Second)
	err = client.startContainer(startCtx, id)
	startCancel()
	if err != nil {
		waitCancel()
		_ = stream.Close()
		<-waitDone
		<-attachDone
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, fmt.Errorf("isolated runtime failed (build runtime/Dockerfile locally and check Docker): %w", err)
	}

	stopCancel := make(chan struct{})
	stopDone := make(chan struct{})
	go func() {
		defer close(stopDone)
		select {
		case <-ctx.Done():
			_ = client.stopContainer(id, 15, 20*time.Second)
		case <-stopCancel:
		}
	}()

	var wres waitResult
	var timedOut bool
	select {
	case wres = <-waitDone:
	case <-ctx.Done():
		timer := time.NewTimer(25 * time.Second)
		select {
		case wres = <-waitDone:
			timer.Stop()
		case <-timer.C:
			timedOut = true
			_ = client.removeContainer(id, 10*time.Second)
			waitCancel()
			_ = stream.Close()
			<-waitDone
		}
	}
	close(stopCancel)

	select {
	case <-attachDone:
	case <-time.After(5 * time.Second):
		_ = stream.Close()
		<-attachDone
	}

	if timedOut {
		<-stopDone
		return 0, ctx.Err()
	}

	if ctx.Err() == nil && wres.err == nil && wres.code >= 0 && wres.code <= 2 {
		cleanupNeeded = false
	} else {
		_ = client.removeContainer(id, 10*time.Second)
		cleanupNeeded = false
	}
	<-stopDone

	if wres.err == nil && wres.code >= 0 && wres.code <= 2 {
		return wres.code, nil
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if wres.err != nil {
		return 0, fmt.Errorf("isolated runtime failed (build runtime/Dockerfile locally and check Docker): %s: %w", strings.TrimSpace(diagnostic.String()), wres.err)
	}
	return 0, fmt.Errorf("isolated runtime failed (build runtime/Dockerfile locally and check Docker): %s: exit status %d", strings.TrimSpace(diagnostic.String()), wres.code)
}

func demuxDockerStream(r io.Reader, stdout, stderr io.Writer) error {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	var hdr [8]byte
	for {
		_, err := io.ReadFull(r, hdr[:])
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		size := int64(binary.BigEndian.Uint32(hdr[4:8]))
		if size == 0 {
			continue
		}
		var dst io.Writer
		switch hdr[0] {
		case 1:
			dst = stdout
		case 2:
			dst = stderr
		default:
			dst = io.Discard
		}
		if _, err := io.CopyN(dst, r, size); err != nil {
			return err
		}
	}
}
