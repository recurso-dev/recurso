package accounting

import "testing"

func TestXeroErrorDetail_ParsesRFC7807AndOAuth(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "validation errors",
			raw:  `{"Elements":[{"ValidationErrors":[{"Message":"Account code must be specified"},{"Message":""}]}]}`,
			want: "Account code must be specified",
		},
		{
			name: "rfc 7807 detail",
			raw:  `{"Type":null,"Title":"Forbidden","Status":403,"Detail":"AuthenticationUnsuccessful","Instance":"abc"}`,
			want: "AuthenticationUnsuccessful",
		},
		{
			name: "rfc 7807 title fallback",
			raw:  `{"Title":"Unauthorized","Status":401,"Detail":null}`,
			want: "Unauthorized",
		},
		{
			name: "oauth error_description",
			raw:  `{"error":"invalid_grant","error_description":"Token expired"}`,
			want: "Token expired",
		},
		{
			name: "plain text fallback",
			raw:  "gateway timeout",
			want: "gateway timeout",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := xeroErrorDetail([]byte(tc.raw)); got != tc.want {
				t.Errorf("xeroErrorDetail = %q, want %q", got, tc.want)
			}
		})
	}
}
