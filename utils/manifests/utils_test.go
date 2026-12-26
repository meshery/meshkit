package manifests

import "testing"

type testcase struct {
	input          string
	expectedOutput string
}

func TestFormatToReadableString(t *testing.T) {
	testCases := []testcase{
		{
			input:          "APIService",
			expectedOutput: "API Service",
		},
		{
			input:          "TrafficSplit",
			expectedOutput: "Traffic Split",
		},
		{
			input:          "CIDRsRanges",
			expectedOutput: "CIDRs Ranges",
		},
		{
			input:          "IPFamiliesWithIPs",
			expectedOutput: "IP Families With IPs",
		},
		{
			input:          "idConnectedToIPs",
			expectedOutput: "id Connected To IPs",
		},
		{
			input:          "MeshSync",
			expectedOutput: "MeshSync",
		},
		{
			input:          "A",
			expectedOutput: "A",
		},
		{
			input:          "x",
			expectedOutput: "x",
		},
		{
			input:          "é",
			expectedOutput: "é",
		},
		{
			input:          "éclair",
			expectedOutput: "éclair",
		},
		{
			input:          "café",
			expectedOutput: "café",
		},
		{
			input:          "caféTime",
			expectedOutput: "café Time",
		},
		{
			input:          "cafeÉclair",
			expectedOutput: "cafe Éclair",
		},
		{
			input:          "aéb",
			expectedOutput: "aéb",
		},
		{
			input:          "",
			expectedOutput: "",
		},
		{
			input:          "EC2NodeClass",
			expectedOutput: "EC2 Node Class",
		},
		{
			input:          "EC2Ip",
			expectedOutput: "EC2 Ip",
		},
		{
			input:          "EC2IpAddress",
			expectedOutput: "EC2 Ip Address",
		},
		{
			input:          "S3Bucket",
			expectedOutput: "S3 Bucket",
		},
		{
			input:          "route53Record",
			expectedOutput: "route53 Record",
		},
		{
			input:          "K8sCluster",
			expectedOutput: "K8s Cluster",
		},
	}
	for _, tt := range testCases {
		output := FormatToReadableString(tt.input)
		if tt.expectedOutput != output {
			t.Fatalf("Expected %s, got %s", tt.expectedOutput, output)
		}
	}
}
